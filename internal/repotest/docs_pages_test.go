package repotest

import (
	"io/fs"
	"regexp"
	"strings"
)

var (
	docFence   = regexp.MustCompile("^(\\s*)(```+|~~~+)(.*)$")
	docHeading = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.*?)(?:\s+#+)?\s*$`)
)

type docPage struct {
	path   string
	lines  []docLine // outside front matter and code blocks
	blocks []docBlock
}

type docLine struct {
	number int
	text   string
}

// docBlock is a fenced code block. Its code has the fence's indentation removed.
type docBlock struct {
	line int // of the opening fence
	info string
	code string
}

func readDocPages(content fs.FS) ([]docPage, error) {
	var pages []docPage
	err := fs.WalkDir(content, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		raw, err := fs.ReadFile(content, p)
		if err != nil {
			return err
		}
		pages = append(pages, parseDocPage(p, string(raw)))
		return nil
	})
	return pages, err
}

func parseDocPage(p, raw string) docPage {
	page := docPage{path: p}
	var indent, fence string
	inFrontMatter := false
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "---" && (i == 0 || inFrontMatter) {
			inFrontMatter = !inFrontMatter
			continue
		}
		if inFrontMatter {
			continue
		}
		m := docFence.FindStringSubmatch(line)
		switch {
		case fence == "" && m != nil:
			indent, fence = m[1], m[2]
			page.blocks = append(page.blocks, docBlock{line: i + 1, info: strings.TrimSpace(m[3])})
		case fence == "":
			page.lines = append(page.lines, docLine{number: i + 1, text: line})
		case m != nil && strings.HasPrefix(m[2], fence) && strings.TrimSpace(m[3]) == "":
			fence = ""
		default:
			page.blocks[len(page.blocks)-1].code += strings.TrimPrefix(line, indent) + "\n"
		}
	}
	return page
}
