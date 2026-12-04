package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DedupeResult summarizes one --dedupe pass.
type DedupeResult struct {
	Scanned    int
	Groups     int
	Duplicates int
	Archived   int
	Updated    int
}

// runXDedupe finds X posts that share a status id and, when apply is true,
// keeps the earliest file, points it at the newest permalink, and moves the
// other copies under <storage-root>/.dedupe-archive/<timestamp>/.
// Files are moved, not deleted. Items that do not share a status id are left
// untouched, including posts whose text happens to match.
func runXDedupe(cfg *Config, apply bool) (DedupeResult, error) {
	mode := "DRY RUN"
	if apply {
		mode = "APPLY"
	}
	log.Printf("[dedupe] %s — storage: %s", mode, cfg.StorageRoot)

	var result DedupeResult
	groups := map[string][]scannedFile{}
	bodies := map[string]string{}

	err := filepath.Walk(cfg.StorageRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if info.Name() == ".dedupe-archive" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(info.Name(), ".md") {
			return nil
		}
		result.Scanned++
		scalars, readErr := readFrontScalars(path)
		if readErr != nil || scalars == nil {
			return nil
		}
		identity := identityFromScalars(scalars)
		if identity == "" {
			return nil
		}
		rel, relErr := filepath.Rel(cfg.StorageRoot, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		file := scannedFile{
			hashID:      scalars["hash_id"],
			relPath:     rel,
			identity:    identity,
			collectedAt: scalars["collected_at"],
		}
		groups[identity] = append(groups[identity], file)
		raw, _ := os.ReadFile(path)
		bodies[rel] = string(raw)
		return nil
	})
	if err != nil {
		return result, err
	}

	stamp := time.Now().UTC().Format("20060102T150405Z")
	for identity, files := range groups {
		if len(files) < 2 {
			continue
		}
		result.Groups++
		keeper := files[0]
		for _, file := range files[1:] {
			keeper = preferKeeper(keeper, file)
		}
		newest := files[0]
		for _, file := range files[1:] {
			if newerThan(file, newest) {
				newest = file
			}
		}
		statusID := strings.TrimPrefix(identity, "x-status:")
		log.Printf("[dedupe] status %s: keep %s", statusID, keeper.relPath)

		keeperScalars, _ := readFrontScalars(filepath.Join(cfg.StorageRoot, filepath.FromSlash(keeper.relPath)))
		updates := keeperUpdates(keeperScalars, bodies[newest.relPath], statusID)
		if len(updates) > 0 {
			log.Printf("[dedupe]   refresh %s (%s)", keeper.relPath, describeUpdates(updates))
		}

		var dups []scannedFile
		for _, file := range files {
			if file.relPath == keeper.relPath {
				continue
			}
			dups = append(dups, file)
			result.Duplicates++
			note := ""
			if bodyDiffers(bodies[keeper.relPath], bodies[file.relPath]) {
				note = " (text differs; both copies kept — the extra file is archived, the keeper body is not replaced)"
			}
			log.Printf("[dedupe]   archive %s%s", file.relPath, note)
		}

		if !apply {
			continue
		}

		if len(updates) > 0 {
			if err := rewriteFrontMatter(cfg.StorageRoot, keeper.relPath, updates); err != nil {
				return result, fmt.Errorf("update %s: %w", keeper.relPath, err)
			}
			result.Updated++
		}
		for _, file := range dups {
			if err := archiveContentFile(cfg.StorageRoot, stamp, file.relPath); err != nil {
				return result, fmt.Errorf("archive %s: %w", file.relPath, err)
			}
			result.Archived++
			if cfg.MetricsRoot != "" {
				if err := retargetMetrics(cfg.MetricsRoot, file.relPath, keeper.relPath); err != nil {
					log.Printf("[dedupe] WARNING: metrics retarget failed for %s: %v", file.relPath, err)
				}
			}
		}
	}

	log.Printf("[dedupe] scanned=%d duplicate_groups=%d extra_files=%d updated=%d archived=%d",
		result.Scanned, result.Groups, result.Duplicates, result.Updated, result.Archived)
	if !apply && result.Duplicates > 0 {
		log.Printf("[dedupe] nothing written — re-run with --dedupe-apply to archive the extra files")
	}
	if result.Duplicates == 0 {
		log.Printf("[dedupe] no X posts share a status id")
	}
	return result, nil
}

func newerThan(a, b scannedFile) bool {
	if a.collectedAt == "" {
		return false
	}
	if b.collectedAt == "" {
		return true
	}
	return a.collectedAt > b.collectedAt
}

// keeperUpdates returns front-matter changes for the file we keep.
// status_id is filled in. The permalink and author are taken from the newest
// copy so a renamed account (leigoto → leixlabs) is what the site links to.
// The body is not rewritten; a differing extra copy stays in the archive.
func keeperUpdates(keeper map[string]string, newestRaw, statusID string) map[string]string {
	newest, _ := frontScalarsFromRaw(newestRaw)
	if keeper == nil {
		keeper = map[string]string{}
	}
	updates := map[string]string{}
	if statusID != "" && keeper["status_id"] != statusID {
		updates["status_id"] = statusID
	}
	if newest == nil {
		return updates
	}
	author := cleanHandle(newest["author_username"])
	if url := canonicalXURL(newest["url"], author); url != "" && url != keeper["url"] && xStatusID(url) == statusID {
		updates["url"] = url
	}
	if author != "" && author != keeper["author_username"] {
		updates["author_username"] = author
	}
	if name := strings.TrimSpace(newest["author_display_name"]); name != "" && name != keeper["author_display_name"] && !strings.ContainsAny(name, "\r\n") {
		updates["author_display_name"] = name
	}
	return updates
}

func describeUpdates(updates map[string]string) string {
	keys := make([]string, 0, len(updates))
	for key := range updates {
		keys = append(keys, key)
	}
	return strings.Join(keys, ", ")
}

func rewriteFrontMatter(storageRoot, rel string, updates map[string]string) error {
	abs := filepath.Join(storageRoot, filepath.FromSlash(rel))
	raw, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	next, err := setFrontMatterScalars(string(raw), updates)
	if err != nil {
		return err
	}
	return os.WriteFile(abs, []byte(next), 0644)
}

func archiveContentFile(storageRoot, stamp, rel string) error {
	src := filepath.Join(storageRoot, filepath.FromSlash(rel))
	dest := filepath.Join(storageRoot, ".dedupe-archive", stamp, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	if _, err := os.Stat(dest); err == nil {
		dest = strings.TrimSuffix(dest, ".md") + "-dup.md"
	}
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

// retargetMetrics rewrites content_path in metrics files that still point at
// an archived duplicate. Image files are not moved or deleted.
func retargetMetrics(metricsRoot, fromRel, toRel string) error {
	fromRel = filepath.ToSlash(fromRel)
	toRel = filepath.ToSlash(toRel)
	return filepath.Walk(metricsRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(info.Name(), ".md") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil
		}
		scalars, _ := frontScalarsFromRaw(string(raw))
		if scalars == nil || filepath.ToSlash(scalars["content_path"]) != fromRel {
			return nil
		}
		next, ferr := setFrontMatterScalars(string(raw), map[string]string{"content_path": toRel})
		if ferr != nil {
			return nil
		}
		return os.WriteFile(path, []byte(next), 0644)
	})
}

func bodyDiffers(a, b string) bool {
	return normalizeBody(a) != normalizeBody(b)
}

func normalizeBody(raw string) string {
	_, body := splitFrontMatter(raw)
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "![") {
			continue
		}
		lines = append(lines, trim)
	}
	return strings.Join(lines, "\n")
}

func splitFrontMatter(raw string) (string, string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(raw, "---\n") {
		return "", raw
	}
	end := strings.Index(raw[4:], "\n---")
	if end < 0 {
		return "", raw
	}
	end += 4
	body := raw[end+4:]
	body = strings.TrimPrefix(body, "\n")
	return raw[:end+4], body
}

func frontScalarsFromRaw(raw string) (map[string]string, error) {
	front, _ := splitFrontMatter(raw)
	if front == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(front, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "-") || strings.TrimSpace(line) == "---" {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" || val == "" {
			continue
		}
		out[key] = unquoteYAML(val)
	}
	return out, nil
}
