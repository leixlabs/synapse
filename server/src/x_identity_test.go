package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestXStatusIdentityIgnoresHandleHostAndQuery(t *testing.T) {
	first := "https://x.com/leigoto/status/2117528909017448957"
	second := "https://twitter.com/leixlabs/status/2117528909017448957?s=20"
	photo := "https://x.com/leixlabs/status/2117528909017448957/photo/1"

	if xStatusID(first) != "2117528909017448957" || xStatusID(second) != xStatusID(first) || xStatusID(photo) != xStatusID(first) {
		t.Fatalf("status ids = %s %s %s", xStatusID(first), xStatusID(second), xStatusID(photo))
	}
	if got := canonicalXURL(second, "leixlabs"); got != "https://x.com/leixlabs/status/2117528909017448957" {
		t.Fatalf("canonical url = %s", got)
	}
	if xStatusID("https://www.bilibili.com/video/BV1") != "" {
		t.Fatal("non-X url should not yield a status id")
	}
}

func TestCollectAndUpsertAreIdempotentForXStatus(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(&Config{StorageRoot: dir}, NewCache(), nil)
	body := "这几天在把 MonoSub 这个工具上架应用市场"
	pos := 0

	first := postItem(t, h, "/collect", xPayload(
		"https://x.com/leigoto/status/2117528909017448957",
		"leigoto",
		body,
		"2026-11-03T08:06:48.000Z",
		nil,
	))
	if first.Code != http.StatusOK {
		t.Fatalf("first collect: %d %s", first.Code, first.Body.String())
	}
	saved := decodeBody(t, first)
	if saved["status"] != "saved" {
		t.Fatalf("status = %#v", saved["status"])
	}

	dup := postItem(t, h, "/collect", xPayload(
		"https://twitter.com/leixlabs/status/2117528909017448957?s=20&t=abc",
		"leixlabs",
		body,
		"2026-11-03T08:06:48.000Z",
		nil,
	))
	if dup.Code != http.StatusConflict {
		t.Fatalf("renamed permalink collect: %d %s", dup.Code, dup.Body.String())
	}
	if decodeBody(t, dup)["id"] != saved["id"] {
		t.Fatalf("duplicate id = %#v, want %#v", decodeBody(t, dup)["id"], saved["id"])
	}

	updated := postItem(t, h, "/upsert", xPayload(
		"https://x.com/leixlabs/status/2117528909017448957/photo/1",
		"leixlabs",
		body,
		"2026-11-03T08:06:48.000Z",
		&pos,
	))
	if updated.Code != http.StatusOK {
		t.Fatalf("upsert: %d %s", updated.Code, updated.Body.String())
	}
	up := decodeBody(t, updated)
	if up["status"] != "updated" || up["id"] != saved["id"] || up["path"] != saved["path"] {
		t.Fatalf("upsert result = %#v, saved = %#v", up, saved)
	}

	matches, err := filepath.Glob(filepath.Join(dir, "2026", "11", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("markdown files = %v, want 1", matches)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		`status_id: "2117528909017448957"`,
		`conversation_id: "2117528909017448957"`,
		`url: "https://x.com/leixlabs/status/2117528909017448957"`,
		`author_username: "leixlabs"`,
		"thread_position: 0",
		`id: "` + saved["id"].(string) + `"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("saved markdown missing %q:\n%s", want, text)
		}
	}

	// A restarted server must still see the status id, not only the original URL hash.
	restarted := NewHandler(&Config{StorageRoot: dir}, NewCache(), nil)
	if _, err := restarted.cache.BuildFromDisk(dir); err != nil {
		t.Fatal(err)
	}
	again := postItem(t, restarted, "/upsert", xPayload(
		"https://mobile.twitter.com/someone/status/2117528909017448957?ref=src",
		"leixlabs",
		body,
		"2026-11-03T08:06:48.000Z",
		nil,
	))
	// Re-posting identical content must not rewrite the file; the status says so.
	if again.Code != http.StatusOK || decodeBody(t, again)["status"] != "unchanged" {
		t.Fatalf("restarted upsert: %d %s", again.Code, again.Body.String())
	}
	matches, _ = filepath.Glob(filepath.Join(dir, "2026", "11", "*.md"))
	if len(matches) != 1 {
		t.Fatalf("files after restart = %v", matches)
	}

	q := url.Values{}
	q.Set("url", "https://x.com/leixlabs/status/2117528909017448957")
	check := httptest.NewRequest(http.MethodGet, "/check?"+q.Encode(), nil)
	rec := httptest.NewRecorder()
	restarted.Check(rec, check)
	if rec.Code != http.StatusOK || decodeBody(t, rec)["exists"] != true {
		t.Fatalf("check: %d %s", rec.Code, rec.Body.String())
	}

	batch := postItem(t, restarted, "/upsert/batch", map[string]any{
		"items": []map[string]any{
			xPayload("https://x.com/leixlabs/status/2117528909017448957", "leixlabs", body, "2026-11-03T08:06:48.000Z", nil),
			xPayload("https://x.com/leixlabs/status/999", "leixlabs", "a different post", "2026-11-04T08:06:48.000Z", nil),
		},
	})
	if batch.Code != http.StatusOK {
		t.Fatalf("batch: %d %s", batch.Code, batch.Body.String())
	}
	batchBody := decodeBody(t, batch)
	// The first item is byte-identical to what is on disk, so it is unchanged;
	// the second one is new.
	if batchBody["unchanged"] != float64(1) || batchBody["updated"] != float64(0) || batchBody["saved"] != float64(1) {
		t.Fatalf("batch counts = %#v", batchBody)
	}
}

func TestDedupeCollapsesSameStatusAndKeepsUniquePosts(t *testing.T) {
	dir := t.TempDir()
	metrics := t.TempDir()
	keeperRel := filepath.Join("2026", "11", "03-x-monosub.md")
	dupRel := filepath.Join("2026", "11", "03-x-monosub-1e346f54.md")
	otherRel := filepath.Join("2026", "11", "17-x-other.md")
	writeMD(t, filepath.Join(dir, keeperRel), `---
id: "cf88e27a0b83ebe3"
hash_id: "cf88e27a0b83ebe33fe33b6518e5d9bf0572cd360c193413f50fcc963ff9bc2e"
source: "X"
url: "https://x.com/leigoto/status/2117528909017448957"
author_username: "leigoto"
author_display_name: "散人阿磊"
collected_at: "2026-11-03T08:35:33.645Z"
---

MonoSub body
`)
	writeMD(t, filepath.Join(dir, dupRel), `---
id: "1e346f548d217e14"
hash_id: "1e346f548d217e1496bc276bbdd1b6f07fcd1f4eaa092a3ddafe7c408f028fe2"
source: "X"
url: "https://x.com/leixlabs/status/2117528909017448957"
author_username: "leixlabs"
author_display_name: "散人阿磊"
collected_at: "2026-12-02T08:38:18.443Z"
---

MonoSub body
`)
	writeMD(t, filepath.Join(dir, otherRel), `---
id: "aaaaaaaaaaaaaaaa"
hash_id: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
source: "X"
url: "https://x.com/leixlabs/status/999"
author_username: "leixlabs"
collected_at: "2026-11-17T00:00:00Z"
---

A different post
`)
	writeMD(t, filepath.Join(metrics, "x", "2026", "11", "03-monosub.md"), `---
content_path: "2026/11/03-x-monosub-1e346f54.md"
url: "https://x.com/leixlabs/status/2117528909017448957"
---
`)
	// Same text, different status: must survive.
	writeMD(t, filepath.Join(dir, "2026", "11", "03-x-same-text.md"), `---
id: "bbbbbbbbbbbbbbbb"
hash_id: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
source: "X"
url: "https://x.com/leixlabs/status/1000"
collected_at: "2026-11-03T01:00:00Z"
---

MonoSub body
`)

	cfg := &Config{StorageRoot: dir, MetricsRoot: metrics}
	dry, err := runXDedupe(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Groups != 1 || dry.Duplicates != 1 || dry.Archived != 0 {
		t.Fatalf("dry run = %+v", dry)
	}
	if _, err := os.Stat(filepath.Join(dir, dupRel)); err != nil {
		t.Fatal("dry run removed a file")
	}

	applied, err := runXDedupe(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if applied.Archived != 1 || applied.Updated != 1 {
		t.Fatalf("apply = %+v", applied)
	}
	if _, err := os.Stat(filepath.Join(dir, dupRel)); !os.IsNotExist(err) {
		t.Fatal("duplicate still in the live tree")
	}
	if _, err := os.Stat(filepath.Join(dir, otherRel)); err != nil {
		t.Fatal("unique post was removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "2026", "11", "03-x-same-text.md")); err != nil {
		t.Fatal("same-text different status was removed")
	}

	keeper, err := os.ReadFile(filepath.Join(dir, keeperRel))
	if err != nil {
		t.Fatal(err)
	}
	text := string(keeper)
	for _, want := range []string{
		`id: "cf88e27a0b83ebe3"`,
		`status_id: "2117528909017448957"`,
		`url: "https://x.com/leixlabs/status/2117528909017448957"`,
		`author_username: "leixlabs"`,
		"MonoSub body",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("keeper missing %q:\n%s", want, text)
		}
	}

	archived := filepath.Join(dir, ".dedupe-archive")
	foundArchive := false
	_ = filepath.Walk(archived, func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(path, "03-x-monosub-1e346f54.md") {
			foundArchive = true
		}
		return nil
	})
	if !foundArchive {
		t.Fatal("duplicate was not archived")
	}

	metricsRaw, err := os.ReadFile(filepath.Join(metrics, "x", "2026", "11", "03-monosub.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(metricsRaw), `content_path: "2026/11/03-x-monosub.md"`) {
		t.Fatalf("metrics content_path not retargeted:\n%s", metricsRaw)
	}

	cache := NewCache()
	if _, err := cache.BuildFromDisk(dir); err != nil {
		t.Fatal(err)
	}
	if cache.Size() != 3 {
		t.Fatalf("cache size = %d, want 3 live files (archive excluded)", cache.Size())
	}
	hashID, rel, ok := cache.Find(CollectedContent{
		Source: "X",
		URL:    "https://x.com/old-name/status/2117528909017448957",
	}, "https://x.com/old-name/status/2117528909017448957")
	if !ok || !strings.HasSuffix(rel, "03-x-monosub.md") {
		t.Fatalf("find keeper = %s %s %v", hashID, rel, ok)
	}

	again, err := runXDedupe(cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if again.Duplicates != 0 {
		t.Fatalf("second pass = %+v", again)
	}
}

func xPayload(url, username, text, timestamp string, position *int) map[string]any {
	payload := map[string]any{
		"source":      "X",
		"type":        "text",
		"text":        text,
		"url":         url,
		"timestamp":   timestamp,
		"collectedAt": "2026-11-03T08:35:33.645Z",
		"author": map[string]any{
			"username":    username,
			"displayName": "散人阿磊",
		},
	}
	if position != nil {
		payload["threadPosition"] = *position
		payload["conversationId"] = "2117528909017448957"
		payload["statusId"] = "2117528909017448957"
	}
	return payload
}

func postItem(t *testing.T, h *Handler, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	var body []byte
	switch item := payload.(type) {
	case map[string]any:
		if path == "/upsert/batch" || path == "/collect/batch" {
			body, _ = json.Marshal(item)
		} else {
			body, _ = json.Marshal(item)
		}
	default:
		body, _ = json.Marshal(payload)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	switch path {
	case "/collect":
		h.Collect(rec, req)
	case "/upsert":
		h.Upsert(rec, req)
	case "/collect/batch":
		h.CollectBatch(rec, req)
	case "/upsert/batch":
		h.UpsertBatch(rec, req)
	default:
		t.Fatalf("unknown path %s", path)
	}
	return rec
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func writeMD(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
