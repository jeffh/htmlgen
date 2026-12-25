package h

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jeffh/gocheck/check"
	"github.com/jeffh/gocheck/gen"
)

func TestRenderEscapingProperty(t *testing.T) {
	inputs := gen.OneOf(gen.StringAny, gen.StringASCII, gen.StringOf(gen.RuneOf("\x00&<>\"'a界")))
	for _, tc := range []struct {
		name    string
		padding int
	}{
		{"short", 0},
		{"near flush threshold", flushThreshold - 1},
		{"multiple chunks", 2*flushThreshold + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := strings.Repeat("x", tc.padding)
			check.Spec(t, check.Config{}, gen.ForAll(inputs, func(s string) check.B {
				value := prefix + s
				var out strings.Builder
				err := Render(&out, func(b *B) {
					b.Div(Attrs("title", value), func(b *B) {
						b.Text(value)
						b.Textf("%s", value)
					})
				})
				if err != nil {
					return check.Fail(err.Error)
				}
				escaped := html.EscapeString(strings.ReplaceAll(value, "\x00", "\uFFFD"))
				attr := "title"
				if value != "" {
					attr += `="` + escaped + `"`
				}
				want := "<div " + attr + ">" + escaped + escaped + "</div>"
				if got := out.String(); got != want {
					return check.Fail(func() string {
						return fmt.Sprintf("suffix %q: got %q, want %q", s, got, want)
					})
				}
				return true
			}))
		})
	}
}

func TestValidNameProperty(t *testing.T) {
	pattern := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:-]*$`)
	names := gen.OneOf(gen.StringASCII, gen.StringAny, gen.StringOf(gen.RuneOf("aZ09_.:-")))
	check.Spec(t, check.Config{}, gen.ForAll(names, func(name string) check.B {
		return check.B(validName(name) == pattern.MatchString(name))
	}))
}

func TestAttributeMergeProperty(t *testing.T) {
	names := gen.Slice(gen.Enum("", "id", "class", "title", "hidden", "data-x", "lang"))
	check.Spec(t, check.Config{}, gen.ForAll(names, func(keys []string) check.B {
		items := make([]AttrBuilder, len(keys))
		var order []string
		last := make(map[string]string)
		for i, key := range keys {
			if key == "" {
				if i%2 == 0 {
					items[i] = Attribute{}
				}
				continue
			}
			if _, seen := last[key]; !seen {
				order = append(order, key)
			}
			last[key] = strconv.Itoa(i)
			items[i] = Attr(key, last[key])
		}
		want := make(Attributes, len(order))
		for i, key := range order {
			want[i] = Attr(key, last[key])
		}
		mid := len(items) / 2
		base := AttrsOf(items[:mid]...)
		before := slices.Clone(base)
		merged := base.With(items[mid:]...)
		all := AttrsOf(items...)
		if !slices.Equal(base, before) || !slices.Equal(merged, want) || !slices.Equal(all, want) {
			return check.Fail(func() string {
				return fmt.Sprintf("keys %q: base %v (was %v), With %v, AttrsOf %v, want %v", keys, base, before, merged, all, want)
			})
		}
		return true
	}))
}
