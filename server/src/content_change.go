package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// contentSignature captures the parts of a stored post that define its content:
// the front matter without volatile fields, plus the body.
//
// `collected_at` records when we last looked at the post, so it changes on every
// sweep. Engagement metrics live in a separate metrics tree and never reach the
// content file. Comparing signatures therefore answers one question: did the
// post itself change?
type contentSignature struct {
	// front holds every front-matter line except the volatile ones, in file
	// order, with list items preserved.
	front []string
	// body is the Markdown body without the trailing image references, which
	// are derived from the image list already present in the front matter.
	body string
}

// volatileFrontKeys are front-matter keys that change without the post changing.
var volatileFrontKeys = map[string]bool{
	"collected_at": true, // refreshed on every collection
}

// readContentSignature parses an existing Markdown file into a signature.
// It returns (nil, nil) when the file is missing or unreadable, so callers can
// treat that as "cannot compare" rather than "changed".
func readContentSignature(path string) (*contentSignature, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	sig := &contentSignature{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	inFront := false
	lineNum := 0
	var bodyLines []string
	bodyStarted := false

	for scanner.Scan() {
		line := scanner.Text()
		lineNum++

		if lineNum == 1 && strings.TrimSpace(line) == "---" {
			inFront = true
			continue
		}
		if inFront {
			if strings.TrimSpace(line) == "---" {
				inFront = false
				bodyStarted = true
				continue
			}
			if shouldSkipFrontLine(line) {
				continue
			}
			sig.front = append(sig.front, line)
			continue
		}
		if bodyStarted {
			bodyLines = append(bodyLines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	sig.body = stripDerivedImageRefs(strings.Join(bodyLines, "\n"))
	return sig, nil
}

// shouldSkipFrontLine drops volatile keys while keeping their list values out.
func shouldSkipFrontLine(line string) bool {
	if line == "" {
		return true
	}
	// Indented lines belong to the preceding key's list. They are only reached
	// when that key was not skipped, so keep them.
	if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "-") {
		return false
	}
	key, _, ok := strings.Cut(line, ":")
	if !ok {
		return false
	}
	return volatileFrontKeys[strings.TrimSpace(key)]
}

// stripDerivedImageRefs removes the `![image](...)` lines that buildMarkdown
// appends for each local image. The image list already lives in the front
// matter, so these lines carry no independent information.
func stripDerivedImageRefs(body string) string {
	lines := strings.Split(body, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "![image](") && strings.HasSuffix(trimmed, ")") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// signatureFromRender produces the signature of what buildMarkdown would write
// for this payload, so it can be compared against the file already on disk.
func signatureFromRender(markdown string) *contentSignature {
	sig := &contentSignature{}
	lines := strings.Split(markdown, "\n")
	inFront := false
	lineNum := 0
	var bodyLines []string
	bodyStarted := false

	for _, line := range lines {
		lineNum++
		if lineNum == 1 && strings.TrimSpace(line) == "---" {
			inFront = true
			continue
		}
		if inFront {
			if strings.TrimSpace(line) == "---" {
				inFront = false
				bodyStarted = true
				continue
			}
			if shouldSkipFrontLine(line) {
				continue
			}
			sig.front = append(sig.front, line)
			continue
		}
		if bodyStarted {
			bodyLines = append(bodyLines, line)
		}
	}
	sig.body = stripDerivedImageRefs(strings.Join(bodyLines, "\n"))
	return sig
}

// equal reports whether two signatures describe the same content.
func (s *contentSignature) equal(other *contentSignature) bool {
	if s == nil || other == nil {
		return false
	}
	if len(s.front) != len(other.front) {
		return false
	}
	for i := range s.front {
		if s.front[i] != other.front[i] {
			return false
		}
	}
	return s.body == other.body
}

// contentUnchanged reports whether writing this payload would leave the stored
// file's content untouched. Image files are keyed by hash id and index, so a
// re-download of the same images is a no-op; a changed image list shows up in
// the front matter and therefore counts as a content change.
func contentUnchanged(storageRoot, relPath, renderedMarkdown string) bool {
	if relPath == "" {
		return false
	}
	stored, err := readContentSignature(filepath.Join(storageRoot, filepath.FromSlash(relPath)))
	if err != nil || stored == nil {
		return false
	}
	return stored.equal(signatureFromRender(renderedMarkdown))
}
