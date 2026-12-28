package markdown

import (
	"regexp"
	"strings"
	"testing"
)

var box = regexp.MustCompile(`<input[^>]*type="checkbox"[^>]*>`)

func checked(html string) (out []bool) {
	for _, b := range box.FindAllString(html, -1) {
		out = append(out, strings.Contains(b, "checked"))
	}
	return out
}

// TestToggleTaskChangesTheClickedBox checks, for every rendered checkbox, that toggling its index
// flips that checkbox in the rendered result and no other, and changes exactly one byte of the note.
func TestToggleTaskChangesTheClickedBox(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		boxes int
	}{
		"plain":             {"- [ ] a\n- [x] b\n* [X] c\n+ [ ] d", 4},
		"numbered":          {"1. [ ] a\n2) [x] b\n10. [ ] c", 3},
		"quoted":            {"> - [ ] a\n> - [x] b\n\n- [ ] c", 3},
		"nested":            {"- [ ] a\n  - [x] b\n    - [ ] c\n- [ ] d", 4},
		"no space":          {"- [ ]tight\n- [ ] b", 2},
		"empty":             {"- [ ]\n- [ ] b", 2},
		"loose list":        {"- [ ] a\n\n- [x] b\n\n  more\n\n- [ ] c", 3},
		"indented code":     {"text\n\n    - [ ] code\n\n- [ ] a", 1},
		"longer fence":      {"````\n```\n- [ ] code\n````\n\n- [ ] a", 1},
		"other fence":       {"```\n~~~\n- [ ] code\n```\n\n- [ ] a", 1},
		"unclosed fence":    {"- [ ] a\n\n```\n- [ ] code", 1},
		"inline code line":  {"```not a fence``` text\n\n- [ ] a", 1},
		"fence in item":     {"- [ ] a\n\n  ```\n  - [ ] code\n  ```\n- [x] b", 2},
		"windows newlines":  {"- [ ] a\r\n- [x] b\r\n\r\n> - [ ] c\r\n", 3},
		"tabs":              {"-\t[ ] a\n\t- [x] b\n- [ ] c", 3},
		"after a heading":   {"# [ ] no\n[ ] no\n- text [ ] no\n- [ ] a", 1},
		"non-ascii":         {"- [ ] ünï\n- [x] 🔒 [ ]\n- [ ] c", 3},
		"raw html is inert": {"<input type=\"checkbox\">\n\n- [ ] a", 1},
	} {
		before := checked(Render(tc.body))
		if len(before) != tc.boxes {
			t.Errorf("%s: %d boxes rendered, want %d", name, len(before), tc.boxes)
		}
		for i := range before {
			next, ok := ToggleTask(tc.body, i)
			if !ok {
				t.Errorf("%s: box %d not found", name, i)
				continue
			}
			after := checked(Render(next))
			for j := range before {
				if len(after) != len(before) || after[j] != (before[j] != (i == j)) {
					t.Errorf("%s: toggling box %d: %v -> %v in %q", name, i, before, after, next)
					break
				}
			}
			diff := 0
			for k := range tc.body {
				if len(next) != len(tc.body) || next[k] != tc.body[k] {
					diff++
				}
			}
			if diff != 1 {
				t.Errorf("%s: toggling box %d changed %d bytes: %q", name, i, diff, next)
			}
		}
		for _, i := range []int{-1, len(before)} {
			if next, ok := ToggleTask(tc.body, i); ok || next != tc.body {
				t.Errorf("%s: index %d should not match a box", name, i)
			}
		}
	}
}

func TestRenderIsSafeHTML(t *testing.T) {
	out := Render("# Hi\n\n```\nfunc a() {\n    indented\n}\n```\n\n<script>alert(1)</script>\n\n[x](javascript:alert(1))")
	if !strings.Contains(out, "<h1>Hi</h1>") || !strings.Contains(out, "    indented") {
		t.Fatal(out)
	}
	if strings.Contains(out, "<script>") || strings.Contains(out, `href="javascript:`) {
		t.Fatal("unsafe output", out)
	}
}
