// Package markdown renders notes to HTML and edits their task-list checkboxes. Both go through the
// same parser, so the Nth checkbox a user clicks is the Nth one that gets changed.
package markdown

import (
	"bytes"
	"html"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
)

var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(gmhtml.WithHardWraps()), // raw HTML is escaped, unsafe URLs are filtered
)

// Render converts GFM text to safe HTML. Raw HTML in the input is escaped by goldmark.
func Render(s string) string {
	var b bytes.Buffer
	if err := md.Convert([]byte(s), &b); err != nil {
		return html.EscapeString(s)
	}
	return b.String()
}

// ToggleTask flips the index-th checkbox that Render shows for s. It reports false if there is none.
func ToggleTask(s string, index int) (string, bool) {
	src := []byte(s)
	marks := taskMarks(src)
	if index < 0 || index >= len(marks) {
		return s, false
	}
	at := marks[index]
	if src[at] == 'x' || src[at] == 'X' {
		src[at] = ' '
	} else {
		src[at] = 'x'
	}
	return string(src), true
}

// taskMarks returns the offset of the character between the brackets of every rendered checkbox.
func taskMarks(src []byte) (marks []int) {
	doc := md.Parser().Parse(text.NewReader(src))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := n.(*extast.TaskCheckBox); !ok || !entering {
			return ast.WalkContinue, nil
		}
		// A checkbox is always the first thing in its block.
		at := n.Parent().Lines().At(0).Start
		for at < len(src) && (src[at] == ' ' || src[at] == '\t') {
			at++
		}
		marks = append(marks, at+1)
		return ast.WalkContinue, nil
	})
	return marks
}
