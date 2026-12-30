package tmdb

// Whether the name a title was searched by differs from its match's (change
// K.C48). It does only where a person would say so.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// leadingArticles are those of English and of the interface's other languages
// that has them.
var leadingArticles = map[string]bool{"the": true, "a": true, "an": true, "der": true, "die": true, "das": true,
	"ein": true, "eine": true}

// andWords are what "&" stands for.
var andWords = map[string]bool{"&": true, "and": true, "und": true, "et": true}

var (
	// trailingArticleRE is a name whose article a list puts behind it:
	// "Quorvex, The".
	trailingArticleRE = regexp.MustCompile(`(?i)^(.*\S)\s*,\s*(the|der|die|das|an|a)\s*$`)
	// trailingYearRE is a name with a year after it, bare or in brackets.
	trailingYearRE = regexp.MustCompile(`^(.*?\S)(?:\s*[(\[]\s*(\d{4})\s*[)\]]|[\s._]+(\d{4}))[\s.]*$`)
)

// plainLetters are the letters no accent comes off, as the letters they are
// written with where they are not at hand. ß is folded with the case.
var plainLetters = strings.NewReplacer("ø", "o", "æ", "ae", "œ", "oe", "đ", "d", "ð", "d", "þ", "th", "ł", "l",
	"ħ", "h", "ŧ", "t", "ı", "i")

// umlauts are German's, as they are spelled out.
var umlauts = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue")

func articleInFront(name string) string { return trailingArticleRE.ReplaceAllString(name, "$2 $1") }

// withoutYear is name without the year after it where that is one of years: a
// number that is none of them is part of the name.
func withoutYear(name string, years []int) string {
	m := trailingYearRE.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	if y, err := strconv.Atoi(m[2] + m[3]); err != nil || !slices.Contains(years, y) {
		return name
	}
	return m[1]
}

// plainWords are the words of name without case, accents and punctuation, "&" a
// word of its own, its umlauts spelled out or not. A mark that is not an accent
// of these scripts is part of its letter and stays.
func plainWords(name string, spelledOut bool) []string {
	name = cases.Fold().String(name)
	if spelledOut {
		name = umlauts.Replace(norm.NFC.String(name))
	}
	name = strings.Map(func(r rune) rune {
		if r >= 0x0300 && r <= 0x036f {
			return -1
		}
		return r
	}, norm.NFKD.String(name))
	name = strings.ReplaceAll(plainLetters.Replace(name), "&", " & ")
	return strings.FieldsFunc(name, func(r rune) bool {
		return r != '&' && !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
}

// nameForms are what a name is compared as: without spaces, with and without a
// leading article, a year of years after it and "&" or a word for it. A name
// that says nothing has none.
func nameForms(name string, years []int) map[string]bool {
	out := map[string]bool{}
	add := func(words []string) {
		form := strings.Join(words, "")
		if strings.ContainsFunc(form, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			out[form] = true
		}
	}
	spellings := []string{name, articleInFront(name), articleInFront(withoutYear(name, years)),
		withoutYear(articleInFront(name), years)}
	for _, spelling := range spellings {
		for _, spelledOut := range []bool{false, true} {
			words := plainWords(spelling, spelledOut)
			var bare, joined []string
			for _, w := range words {
				if w != "&" {
					bare = append(bare, w)
				}
				if andWords[w] {
					w = "&"
				}
				joined = append(joined, w)
			}
			// "A & B" starts with no article.
			article := len(words) > 1 && leadingArticles[words[0]] && !andWords[words[1]]
			for _, list := range [][]string{bare, joined} {
				add(list)
				if article {
					add(list[1:])
				}
			}
		}
	}
	return out
}

// nameDiffers reports whether name is none of the match's titles, years being
// the one searched for and the match's. Where one of the two says nothing as it
// is compared, nothing differs.
func nameDiffers(name string, years []int, titles ...string) bool {
	forms, compared := nameForms(name, years), false
	if len(forms) == 0 {
		return false
	}
	for _, title := range titles {
		for other := range nameForms(title, years) {
			if forms[other] {
				return false
			}
			compared = true
		}
	}
	return compared
}
