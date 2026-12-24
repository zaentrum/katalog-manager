package graph

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The write of a title's fields one by one (change K.C6).

// FieldEnricher asks what enrichment gives of a title's fields now, and writes
// nothing (implemented by tmdb). An error that is store.ErrEnrichmentUnavailable
// says that it gave no answer.
type FieldEnricher interface {
	EnrichedFields(ctx context.Context, id string, fields []string) (store.MatchFields, error)
}

// FileNames reads what the name of a title's file says of it (implemented by the
// scanner).
type FileNames interface {
	NameFields(ctx context.Context, id string) (store.NameFields, error)
}

// itemFields are the values of ItemField, and the fields they name in the store.
var itemFields = map[string]string{
	"TITLE":          details.Title,
	"SORT_TITLE":     store.HandSortTitle,
	"ORIGINAL_TITLE": details.OriginalTitle,
	"YEAR":           details.Year,
	"TAGLINE":        store.FieldTagline,
	"DESCRIPTION":    details.Description,
	"GENRES":         details.Genres,
	"TAGS":           store.FieldTags,
	"MIN_AGE":        store.FieldMinAge,
}

// nullStrings is a [String!] that tells null, or a list, from a value not given.
type nullStrings struct {
	Value []string
	Set   bool
}

func (*nullStrings) ImplementsGraphQLType(name string) bool { return name == "[String!]" }
func (*nullStrings) Nullable()                              {}

func (l *nullStrings) UnmarshalGraphQL(input any) error {
	if _, is := input.(notSent); is {
		return nil
	}
	l.Set = true
	values, ok := input.([]any)
	if !ok && input != nil {
		values = []any{input} // one value is a list of one
	}
	for _, v := range values {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("wrong type for a list of texts: %T", v)
		}
		l.Value = append(l.Value, s)
	}
	return nil
}

type itemFieldsInput struct {
	Title         fieldText
	SortTitle     fieldText
	OriginalTitle fieldText
	Year          fieldNumber
	Tagline       fieldText
	Description   fieldText
	Genres        nullStrings
	Tags          nullStrings
	MinAge        fieldNumber
}

// fieldRefused is a write refused for the value of one field, nothing changed.
type fieldRefused struct{ field, why string }

func (e *fieldRefused) Error() string { return e.why }

// Extensions are the GraphQL error's: its code, and the field.
func (e *fieldRefused) Extensions() map[string]any {
	return map[string]any{"code": "ITEM_FIELD", "field": e.field}
}

const (
	wordsTitle    = "Give the title a name of 1 to 255 characters."
	words255      = "Use 255 characters at most."
	words500      = "Use 500 characters at most."
	wordsYear     = "Use a year from 1888 to 2100."
	wordsGenres   = "Use 20 genres at most, each of 80 characters at most."
	wordsTags     = "Use 100 tags at most, each of 120 characters at most."
	wordsMinAge   = "Use a whole number from 0 to 21."
	wordsControl  = "Leave out the characters that can't be shown."
	wordsBothWays = "Set a field or give it back, not both."
)

// toWrite is the write in asks for, with the fields back given back; a
// *fieldRefused for a value that is none.
func (in *itemFieldsInput) toWrite(back []string) (w store.FieldsWrite, err error) {
	refuse := func(field, why string) {
		if err == nil {
			err = &fieldRefused{field, why}
		}
	}
	text := func(name string, v fieldText, into *string, most int, why string) {
		if !v.Set {
			return
		}
		w.Set = append(w.Set, itemFields[name])
		if v.Value != nil {
			*into = strings.TrimSpace(*v.Value)
		}
		if most > 0 && utf8.RuneCountInString(*into) > most {
			refuse(name, why)
		} else if !shown(*into, name == "DESCRIPTION") {
			refuse(name, wordsControl)
		}
	}
	number := func(name string, v fieldNumber, into **int32, least, most int32, why string) {
		if !v.Set {
			return
		}
		w.Set = append(w.Set, itemFields[name])
		if *into = v.Value; v.Value != nil && (*v.Value < least || *v.Value > most) {
			refuse(name, why)
		}
	}
	list := func(name string, v nullStrings, into *[]string, most, length int, why string) {
		if !v.Set {
			return
		}
		w.Set = append(w.Set, itemFields[name])
		for _, one := range v.Value {
			if one = strings.TrimSpace(one); one == "" || slices.Contains(*into, one) {
				continue
			}
			if *into = append(*into, one); utf8.RuneCountInString(one) > length {
				refuse(name, why)
			} else if !shown(one, false) {
				refuse(name, wordsControl)
			}
		}
		if len(*into) > most {
			refuse(name, why)
		}
	}
	text("TITLE", in.Title, &w.Title, 255, wordsTitle)
	if in.Title.Set && !strings.ContainsFunc(w.Title, visible) {
		refuse("TITLE", wordsTitle)
	}
	text("SORT_TITLE", in.SortTitle, &w.SortTitle, 255, words255)
	text("ORIGINAL_TITLE", in.OriginalTitle, &w.OriginalTitle, 255, words255)
	number("YEAR", in.Year, &w.Year, 1888, 2100, wordsYear)
	text("TAGLINE", in.Tagline, &w.Tagline, 500, words500)
	text("DESCRIPTION", in.Description, &w.Description, 0, "")
	list("GENRES", in.Genres, &w.Genres, 20, 80, wordsGenres)
	list("TAGS", in.Tags, &w.Tags, 100, 120, wordsTags)
	number("MIN_AGE", in.MinAge, &w.MinAge, 0, 21, wordsMinAge)
	for _, name := range back {
		f := itemFields[name]
		if slices.Contains(w.Set, f) {
			refuse(name, wordsBothWays)
		}
		if !slices.Contains(w.Back, f) {
			w.Back = append(w.Back, f)
		}
	}
	return w, err
}

// shown reports whether s is a text without control characters, apart from the
// breaks of a text of several lines, and without the two that turn the letters
// after them round, whatever these are.
func shown(s string, lines bool) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r == '\u202d' || r == '\u202e' || unicode.IsControl(r) && !(lines && (r == '\n' || r == '\r' || r == '\t'))
	})
}

// visible reports whether r shows something of itself, as a blank, a zero width
// space or a byte order mark does not.
func visible(r rune) bool {
	return !unicode.IsSpace(r) && !unicode.IsControl(r) &&
		!unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// UpdateItemFields is Mutation.updateItemFields. What enrichment gives of a
// field given back is asked with nothing held, and asked again when the title
// has another match by the time of the write.
func (r *Resolver) UpdateItemFields(ctx context.Context, args struct {
	ID       graphql.ID
	Set      *itemFieldsInput
	GiveBack *[]string
}) (*itemResolver, error) {
	if err := r.allow(ctx, "Mutation.updateItemFields"); err != nil {
		return nil, err
	}
	id := string(args.ID)
	set, back := args.Set, []string(nil)
	if set == nil {
		set = &itemFieldsInput{}
	}
	if args.GiveBack != nil {
		back = *args.GiveBack
	}
	w, err := set.toWrite(back)
	if err != nil {
		return nil, err
	}
	w.By = auth.Actor(ctx, "katalog-manager")
	if len(w.Set)+len(w.Back) > 0 {
		if err := r.writeFields(ctx, id, w); err != nil {
			return nil, fieldsError(id, busyError(err))
		}
	}
	it, err := r.store.GetItemBase(ctx, id)
	if err != nil {
		return nil, fieldsError(id, err)
	}
	if it == nil {
		return nil, noSuchItem(id)
	}
	return newItemResolver(it, r.store, r.lib), nil
}

// fieldsError is err for the caller: a refusal as it is; any other, as the
// database's, is logged, and the caller is told no more than that it failed.
func fieldsError(id string, err error) error {
	var refused *ExtraRefused
	if errors.As(err, &refused) {
		return err
	}
	log.Printf("graph: the fields of %s could not be written or read: %v", id, err)
	return Refused(http.StatusInternalServerError, "CATALOG_FAILED", "The catalog could not do this. Look at the title before you try again.")
}

func noSuchItem(id string) error {
	return Refused(http.StatusNotFound, "NOT_FOUND", "there is no item %s", id)
}

func (r *Resolver) writeFields(ctx context.Context, id string, w store.FieldsWrite) error {
	files, err := library.ScanSidecars(ctx, r.store.Pool())
	if err != nil {
		return err
	}
	var name store.NameFields
	if r.svc.Names != nil && slices.ContainsFunc(w.Back, func(f string) bool {
		return f == details.Title || f == store.HandSortTitle || f == details.Year
	}) {
		if name, err = r.svc.Names.NameFields(ctx, id); err != nil {
			return err
		}
	}
	var match *store.MatchFields
	for range 4 {
		found, err := r.store.WriteFields(ctx, id, w, files, name, match)
		if err == nil && !found {
			return noSuchItem(id)
		}
		if !errors.Is(err, store.ErrAskEnrichment) {
			return err
		}
		if r.svc.Fields == nil {
			return enrichmentUnavailable()
		}
		m, err := r.svc.Fields.EnrichedFields(ctx, id, w.Back)
		if errors.Is(err, store.ErrEnrichmentUnavailable) {
			log.Printf("graph: the fields %v of %s could not be given back: %v", w.Back, id, err)
			return enrichmentUnavailable()
		}
		if err != nil {
			return err
		}
		match = &m
	}
	return fmt.Errorf("%w: the match of %s kept changing", store.ErrBusy, id)
}

func enrichmentUnavailable() error {
	return Refused(http.StatusServiceUnavailable, "ENRICHMENT_UNAVAILABLE", "Enrichment gives no answer. Nothing was changed. Try again later.")
}
