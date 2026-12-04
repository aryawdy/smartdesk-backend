package classifier

import (
	"strings"
	"unicode"
)

var stopwords = toSet(strings.Fields(`
yang dan di ke dari untuk pada dengan ini itu saya kami kita anda adalah atau juga sudah belum
akan ada dalam oleh karena agar sebagai para bisa dapat lebih sangat sekali nya
the a an and or of to in on for with is are was were be been this that it my our we you i at by from as
`))

// Indonesian suffixes removed by the light stemmer, longest first.
var suffixes = []string{"kannya", "annya", "kan", "nya", "lah", "kah", "an", "i"}

// Preprocess applies case folding, cleaning, tokenizing, stopword removal and
// light suffix stemming, in the order described in the SmartDesk paper.
func Preprocess(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		if len(f) < 2 || stopwords[f] {
			continue
		}
		tokens = append(tokens, stem(f))
	}
	return tokens
}

func stem(w string) string {
	// Passive prefix "di-" ("diakses" -> "akses"); keep at least 4 letters.
	if strings.HasPrefix(w, "di") && len(w)-2 >= 4 {
		w = w[2:]
	}
	for _, s := range suffixes {
		// Keep at least 4 letters so short roots ("mati", "down") stay intact.
		if strings.HasSuffix(w, s) && len(w)-len(s) >= 4 {
			return strings.TrimSuffix(w, s)
		}
	}
	return w
}

func toSet(words []string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}
