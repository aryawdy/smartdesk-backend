// Package integration exercises the whole HTTP API against a real PostgreSQL.
// It is skipped unless TEST_DATABASE_URL is set. Every run uses its own
// schema, which is dropped afterwards, so it is safe on a shared database.
package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/aryawdy/smartdesk-backend/internal/app"
	"github.com/aryawdy/smartdesk-backend/internal/attachment"
	"github.com/aryawdy/smartdesk-backend/internal/classifier"
	"github.com/aryawdy/smartdesk-backend/internal/config"
	"github.com/aryawdy/smartdesk-backend/internal/identity"
	"github.com/aryawdy/smartdesk-backend/internal/notification"
	"github.com/aryawdy/smartdesk-backend/internal/platform/db"
	"github.com/aryawdy/smartdesk-backend/migrations"
)

const (
	demoPassword = "demo-password-123" // test-only value
	pngBase64    = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
)

type env struct {
	t    *testing.T
	srv  *httptest.Server
	pool *pgxpool.Pool
	app  *app.App
}

func setup(t *testing.T) *env {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "it_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if err := identity.SeedDemo(ctx, pool, demoPassword); err != nil {
		t.Fatal(err)
	}

	model, err := classifier.NewDefault("")
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachment.NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	appCfg := config.Config{
		JWTSecret: strings.Repeat("s", 32), AccessTTL: time.Hour, RefreshTTL: time.Hour,
		ConfidenceThreshold: 0.5, MaxUploadBytes: 5 << 20, SignedURLTTL: time.Minute,
		WorkerInterval: time.Hour,
	}
	a, err := app.New(appCfg, pool, model, store, notification.LogPusher{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler)
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, pool: pool, app: a}
}

type resp struct {
	status int
	header http.Header
	body   []byte
}

func (r resp) json() map[string]any {
	var m map[string]any
	_ = json.Unmarshal(r.body, &m)
	return m
}

func (e *env) do(method, path, token string, body any, headers ...string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return e.send(req)
}

func (e *env) send(req *http.Request) resp {
	e.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{status: res.StatusCode, header: res.Header, body: b}
}

func (e *env) expect(r resp, want int) resp {
	e.t.Helper()
	if r.status != want {
		e.t.Fatalf("status = %d, want %d; body: %s", r.status, want, r.body)
	}
	return r
}

func (e *env) login(email string) (access, refresh string) {
	e.t.Helper()
	r := e.expect(e.do("POST", "/v1/auth/login", "", map[string]string{"email": email, "password": demoPassword}), 200).json()
	return r["access_token"].(string), r["refresh_token"].(string)
}

func (e *env) createTicket(token, key, subject, desc, category string) resp {
	return e.do("POST", "/v1/tickets", token, map[string]string{
		"subject": subject, "description": desc, "category": category,
	}, "Idempotency-Key", key)
}

func version(d map[string]any) int { return int(d["version"].(float64)) }

func (e *env) upload(token, ticketID, kind, filename string, content []byte) resp {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if kind != "" {
		_ = mw.WriteField("kind", kind)
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	h.Set("Content-Type", "application/octet-stream")
	part, _ := mw.CreatePart(h)
	_, _ = part.Write(content)
	_ = mw.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+"/v1/tickets/"+ticketID+"/attachments", &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return e.send(req)
}

func TestFullTicketFlow(t *testing.T) {
	e := setup(t)

	customer, _ := e.login("ahmad.fauzi@smartdesk.test")
	budi, _ := e.login("budi.santoso@smartdesk.test")
	maya, _ := e.login("maya.sari@smartdesk.test")
	supervisor, _ := e.login("hendra.pratama@smartdesk.test")

	t.Run("login rejects wrong password and unknown email alike", func(t *testing.T) {
		e.expect(e.do("POST", "/v1/auth/login", "", map[string]string{"email": "ahmad.fauzi@smartdesk.test", "password": "wrong-password"}), 401)
		e.expect(e.do("POST", "/v1/auth/login", "", map[string]string{"email": "nobody@smartdesk.test", "password": "wrong-password"}), 401)
	})

	t.Run("protected routes need a token and the right role", func(t *testing.T) {
		e.expect(e.do("GET", "/v1/tickets", "", nil), 401)
		e.expect(e.do("GET", "/v1/supervisor/summary", customer, nil), 403)
		e.expect(e.createTicket(budi, "k-tech", "x", "y", "other"), 403)
	})

	var ticketID string
	var ticket map[string]any

	t.Run("customer creates an urgent ticket that is classified, scheduled and routed", func(t *testing.T) {
		e.expect(e.createTicket(customer, "", "Server down", "Server database mati", "network_server"), 400)

		r := e.expect(e.createTicket(customer, "key-1", "Server database tidak dapat diakses",
			"Server database produksi mati, semua pengguna tidak bisa akses", "network_server"), 201)
		ticket = r.json()
		ticketID = ticket["id"].(string)
		if ticket["priority"] != "urgent" || ticket["status"] != "assigned" {
			t.Fatalf("priority/status = %v/%v, want urgent/assigned", ticket["priority"], ticket["status"])
		}
		if ticket["needs_review"] != false {
			t.Errorf("needs_review = %v, want false", ticket["needs_review"])
		}
		assignee, _ := ticket["assignee"].(map[string]any)
		if assignee["name"] != "Budi Santoso" {
			t.Errorf("assignee = %v, want Budi Santoso (matching skill)", assignee)
		}
		pred := ticket["prediction"].(map[string]any)
		if pred["model_version"] == "" || pred["confidence"].(float64) <= 0 {
			t.Errorf("prediction not stored: %v", pred)
		}
		sla := ticket["sla"].(map[string]any)
		if sla["remaining_seconds"] == nil {
			t.Errorf("sla missing remaining_seconds: %v", sla)
		}
	})

	t.Run("retrying with the same idempotency key does not duplicate", func(t *testing.T) {
		r := e.expect(e.createTicket(customer, "key-1", "Server database tidak dapat diakses",
			"Server database produksi mati, semua pengguna tidak bisa akses", "network_server"), 201)
		if r.header.Get("Idempotent-Replayed") != "true" || r.json()["id"] != ticketID {
			t.Errorf("expected replay of ticket %s, got %v (header %q)", ticketID, r.json()["id"], r.header.Get("Idempotent-Replayed"))
		}
		list := e.expect(e.do("GET", "/v1/tickets", customer, nil), 200).json()
		if list["total"].(float64) != 1 {
			t.Errorf("total tickets = %v, want 1", list["total"])
		}
		e.expect(e.createTicket(customer, "key-1", "Different subject", "different body", "software"), 422)
	})

	t.Run("only participants can see the ticket", func(t *testing.T) {
		e.expect(e.do("GET", "/v1/tickets/"+ticketID, maya, nil), 404)
		other := e.expect(e.do("POST", "/v1/auth/register", "", map[string]string{
			"name": "Other User", "email": "other@smartdesk.test", "password": "another-password"}), 201).json()
		e.expect(e.do("GET", "/v1/tickets/"+ticketID, other["access_token"].(string), nil), 404)
		e.expect(e.do("GET", "/v1/tickets/"+ticketID, budi, nil), 200)
		e.expect(e.do("GET", "/v1/tickets/"+ticketID, supervisor, nil), 200)
	})

	t.Run("technician works the ticket with optimistic locking", func(t *testing.T) {
		v := version(ticket)
		e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", customer,
			map[string]any{"status": "in_progress", "expected_version": v}), 403)
		e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", budi,
			map[string]any{"status": "resolved", "expected_version": v}), 422) // cannot skip in_progress

		d := e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", budi,
			map[string]any{"status": "in_progress", "expected_version": v}), 200).json()
		if d["status"] != "in_progress" || version(d) != v+1 {
			t.Fatalf("after start: status=%v version=%v", d["status"], d["version"])
		}
		e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", budi,
			map[string]any{"status": "waiting_customer", "expected_version": v}), 409) // stale
		e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", budi,
			map[string]any{"status": "resolved", "expected_version": v + 1}), 400) // note required

		d = e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", budi,
			map[string]any{"status": "resolved", "expected_version": v + 1,
				"note": "Restart load balancer dan failover instance", "parts": []string{"SFP+ Module 10Gbps"}}), 200).json()
		ticket = d
		if d["sla"].(map[string]any)["responded_at"] == nil || d["sla"].(map[string]any)["resolved_at"] == nil {
			t.Errorf("sla timestamps not set: %v", d["sla"])
		}
	})

	t.Run("customer closes the ticket, rates it once, and cannot reopen it", func(t *testing.T) {
		e.expect(e.do("POST", "/v1/tickets/"+ticketID+"/csat", customer, map[string]any{"rating": 5}), 422) // not closed yet
		v := version(ticket)
		d := e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", customer,
			map[string]any{"status": "closed", "expected_version": v}), 200).json()
		ticket = d
		e.expect(e.do("POST", "/v1/tickets/"+ticketID+"/csat", customer, map[string]any{"rating": 6}), 400)
		e.expect(e.do("POST", "/v1/tickets/"+ticketID+"/csat", customer, map[string]any{"rating": 5, "comment": "Cepat"}), 201)
		e.expect(e.do("POST", "/v1/tickets/"+ticketID+"/csat", customer, map[string]any{"rating": 4}), 409)
		e.expect(e.do("PATCH", "/v1/tickets/"+ticketID+"/status", customer,
			map[string]any{"status": "in_progress", "expected_version": version(d)}), 403)
		e.expect(e.do("POST", "/v1/tickets/"+ticketID+"/comments", customer, map[string]any{"body": "hello"}), 422)
	})

	var lowID string
	var low map[string]any
	t.Run("ambiguous text is flagged for supervisor review and can be overridden", func(t *testing.T) {
		low = e.expect(e.createTicket(customer, "key-low", "zzz qqq", "xyzzy plugh", "software"), 201).json()
		lowID = low["id"].(string)
		if low["needs_review"] != true {
			t.Fatalf("needs_review = %v, want true (confidence %v)", low["needs_review"], low["probability"])
		}
		q := e.expect(e.do("GET", "/v1/tickets?needs_review=true", supervisor, nil), 200).json()
		if q["total"].(float64) != 1 {
			t.Errorf("review queue total = %v, want 1", q["total"])
		}
		e.expect(e.do("GET", "/v1/tickets?needs_review=true", customer, nil), 403)

		body := func(v int, reason string) map[string]any {
			return map[string]any{"priority": "high", "reason": reason, "expected_version": v}
		}
		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/priority-override", supervisor, body(version(low), "")), 400)
		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/priority-override", supervisor, body(version(low)+5, "ok")), 409)
		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/priority-override", budi, body(version(low), "ok")), 403)
		d := e.expect(e.do("POST", "/v1/tickets/"+lowID+"/priority-override", supervisor,
			body(version(low), "Dampak ke satu divisi")), 200).json()
		low = d
		if d["priority"] != "high" || d["needs_review"] != false {
			t.Errorf("after override: priority=%v needs_review=%v", d["priority"], d["needs_review"])
		}
	})

	t.Run("supervisor reassigns and the technician escalates", func(t *testing.T) {
		if low["assignee"].(map[string]any)["name"] != "Maya Sari" {
			t.Fatalf("software ticket assignee = %v, want Maya Sari (matching skill)", low["assignee"])
		}
		var budiID string
		if err := e.pool.QueryRow(context.Background(), `SELECT id::text FROM users WHERE email = 'budi.santoso@smartdesk.test'`).Scan(&budiID); err != nil {
			t.Fatal(err)
		}
		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/assign", supervisor,
			map[string]any{"technician_id": budiID, "expected_version": version(low) - 1}), 409) // stale
		d := e.expect(e.do("POST", "/v1/tickets/"+lowID+"/assign", supervisor,
			map[string]any{"technician_id": budiID, "expected_version": version(low)}), 200).json()
		low = d
		if d["assignee"].(map[string]any)["name"] != "Budi Santoso" {
			t.Fatalf("assignee = %v", d["assignee"])
		}
		e.expect(e.do("GET", "/v1/tickets/"+lowID, maya, nil), 404) // previous technician lost access

		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/escalate", budi,
			map[string]any{"expected_version": version(low)}), 400) // reason is required
		d = e.expect(e.do("POST", "/v1/tickets/"+lowID+"/escalate", budi,
			map[string]any{"reason": "Butuh akses L3", "expected_version": version(low)}), 200).json()
		if d["status"] != "escalated" {
			t.Fatalf("status = %v, want escalated", d["status"])
		}
		inbox := e.expect(e.do("GET", "/v1/notifications", supervisor, nil), 200).json()["items"].([]any)
		var seen bool
		for _, n := range inbox {
			seen = seen || n.(map[string]any)["type"] == "escalated"
		}
		if !seen {
			t.Error("supervisor did not receive an escalation notification")
		}
	})

	t.Run("comments notify the other participants", func(t *testing.T) {
		before := e.expect(e.do("GET", "/v1/notifications?unread=true", budi, nil), 200).json()["items"].([]any)
		e.expect(e.do("POST", "/v1/tickets/"+lowID+"/comments", customer, map[string]any{"body": "Ada update?"}), 201)
		after := e.expect(e.do("GET", "/v1/notifications?unread=true", budi, nil), 200).json()["items"].([]any)
		if len(after) != len(before)+1 {
			t.Errorf("unread for technician = %d, want %d", len(after), len(before)+1)
		}
		first := after[0].(map[string]any)
		e.expect(e.do("POST", "/v1/notifications/"+first["id"].(string)+"/read", budi, nil), 204)
		e.expect(e.do("POST", "/v1/notifications/"+first["id"].(string)+"/read", customer, nil), 404)
	})

	t.Run("attachments are validated by content and served by signed URL", func(t *testing.T) {
		png, _ := base64.StdEncoding.DecodeString(pngBase64)
		e.expect(e.upload(customer, lowID, "", "../../evil.png", []byte("not an image at all")), 415)
		r := e.expect(e.upload(customer, lowID, "", "../../shot.png", png), 201).json()
		if r["filename"] != "shot.png" {
			t.Errorf("filename not sanitized: %v", r["filename"])
		}
		e.expect(e.upload(customer, lowID, "proof", "p.png", png), 403)
		e.expect(e.upload(maya, lowID, "", "p.png", png), 404)

		u := e.expect(e.do("GET", "/v1/attachments/"+r["id"].(string)+"/url", customer, nil), 200).json()["url"].(string)
		got := e.expect(e.do("GET", u, "", nil), 200)
		if got.header.Get("Content-Type") != "image/png" || !bytes.Equal(got.body, png) {
			t.Errorf("download mismatch: %s", got.header.Get("Content-Type"))
		}
		e.expect(e.do("GET", strings.Replace(u, "sig=", "sig=00", 1), "", nil), 403)
		e.expect(e.do("GET", "/v1/attachments/"+r["id"].(string)+"/url", budi, nil), 200)
		e.expect(e.do("GET", "/v1/attachments/"+r["id"].(string)+"/url", maya, nil), 404)
	})

	t.Run("worker escalates tickets past their SLA", func(t *testing.T) {
		d := e.expect(e.createTicket(customer, "key-sla", "Printer offline", "Printer offline tidak bisa cetak", "hardware"), 201).json()
		id := d["id"].(string)
		if _, err := e.pool.Exec(context.Background(),
			`UPDATE sla_tracking SET resolution_deadline = now() - interval '1 minute' WHERE ticket_id = $1`, id); err != nil {
			t.Fatal(err)
		}
		e.app.Worker.RunOnce(context.Background())
		got := e.expect(e.do("GET", "/v1/tickets/"+id, supervisor, nil), 200).json()
		if got["status"] != "escalated" || got["sla"].(map[string]any)["escalation_level"].(float64) != 2 {
			t.Errorf("status=%v level=%v, want escalated/2", got["status"], got["sla"])
		}
		inbox := e.expect(e.do("GET", "/v1/notifications", supervisor, nil), 200).json()["items"].([]any)
		found := false
		for _, n := range inbox {
			if n.(map[string]any)["type"] == "sla_breached" {
				found = true
			}
		}
		if !found {
			t.Error("supervisor did not receive an sla_breached notification")
		}
		// Running again must not duplicate the breach handling.
		e.app.Worker.RunOnce(context.Background())
		var n int
		_ = e.pool.QueryRow(context.Background(),
			`SELECT count(*) FROM audit_logs WHERE ticket_id = $1 AND action = 'sla_breached'`, id).Scan(&n)
		if n != 1 {
			t.Errorf("sla_breached audit entries = %d, want 1", n)
		}
	})

	t.Run("dashboards and team load respond", func(t *testing.T) {
		s := e.expect(e.do("GET", "/v1/supervisor/summary", supervisor, nil), 200).json()
		if s["active_tickets"].(float64) < 1 {
			t.Errorf("summary = %v", s)
		}
		e.expect(e.do("GET", "/v1/team/load", supervisor, nil), 200)
		e.expect(e.do("GET", "/v1/dashboard", customer, nil), 200)
		e.expect(e.do("GET", "/v1/dashboard", supervisor, nil), 403)
	})

	t.Run("refresh rotates tokens and reuse revokes the session", func(t *testing.T) {
		_, refresh := e.login("ahmad.fauzi@smartdesk.test")
		r := e.expect(e.do("POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": refresh}), 200).json()
		next := r["refresh_token"].(string)
		if next == refresh {
			t.Fatal("refresh token was not rotated")
		}
		e.expect(e.do("POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": refresh}), 401) // reuse
		e.expect(e.do("POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": next}), 401)    // family revoked
	})

	t.Run("logout revokes the session", func(t *testing.T) {
		_, refresh := e.login("ahmad.fauzi@smartdesk.test")
		e.expect(e.do("POST", "/v1/auth/logout", "", map[string]string{"refresh_token": refresh}), 204)
		e.expect(e.do("POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": refresh}), 401)
	})

	t.Run("device push token can be registered", func(t *testing.T) {
		e.expect(e.do("POST", "/v1/devices/push-token", customer, map[string]string{"token": "fcm-token-1", "platform": "android"}), 204)
		e.expect(e.do("POST", "/v1/devices/push-token", customer, map[string]string{"token": "fcm-token-1", "platform": "windows"}), 400)
	})
}
