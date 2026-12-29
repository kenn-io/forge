// Command svelterefs reports Markdown headings and destination byte ranges
// to scripts/update-svelte-skills.py without reformatting the source.
package main

import (
	"encoding/json/v2"
	"log"
	"os"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/parser"
	"github.com/yuin/goldmark/v2/text"
)

type page struct {
	Headings []string `json:"headings"`
	Links    [][2]int `json:"links"`
}

func main() {
	var sources map[string]string
	if err := json.UnmarshalRead(os.Stdin, &sources); err != nil {
		log.Fatal(err)
	}
	pages := make(map[string]page, len(sources))
	for path, source := range sources {
		pages[path] = parsePage([]byte(source))
	}
	if err := json.MarshalWrite(os.Stdout, pages); err != nil {
		log.Fatal(err)
	}
}

func parsePage(source []byte) page {
	var result page
	_ = ast.Walk(parser.New().Parse(source), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		// Reference uses share their definition's range. Emit it only once.
		var dest text.SingleLineValue
		switch node := n.(type) {
		case *ast.Heading:
			result.Headings = append(result.Headings, text.NewLines(node.Source()).Str(source))
		case *ast.LinkReferenceDefinition:
			dest = node.Destination
		case *ast.Link:
			if node.Reference == nil {
				dest = node.Destination
			}
		case *ast.Image:
			if node.Reference == nil {
				dest = node.Destination
			}
		}
		if !dest.IsEmpty() {
			index := dest.Index()
			result.Links = append(result.Links, [2]int{index.Start, index.Stop})
		}
		return ast.WalkContinue, nil
	})
	return result
}
