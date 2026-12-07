package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newChangeHandler builds a handler with a metrics root so metric writes are
// exercised alongside content writes.
func newChangeHandler(t *testing.T) (*Handler, string, string) {
	t.Helper()
	storage := t.TempDir()
	metrics := t.TempDir()
	return NewHandler(&Config{StorageRoot: storage, MetricsRoot: metrics}, NewCache(), nil), storage, metrics
}

// upsertOne posts a single item through /upsert/batch and returns its result.
func upsertOne(t *testing.T, h *Handler, payload map[string]any) map[string]any {
	t.Helper()
	rec := postItem(t, h, "/upsert/batch", map[string]any{"items": []any{payload}})
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 {
		t.Fatalf("results = %#v", body.Results)
	}
	return body.Results[0]
}

func countMarkdown(t *testing.T, root string) int {
	t.Helper()
	n := 0
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".md") {
			n++
		}
		return nil
	})
	return n
}

func TestRepostingIdenticalContentIsUnchanged(t *testing.T) {
	h, storage, _ := newChangeHandler(t)
	payload := xPayload("https://x.com/leixlabs/status/2117528909017448957", "leixlabs", "同样的内容", "2026-11-03T08:06:48.000Z", nil)

	first := upsertOne(t, h, payload)
	if first["status"] != "saved" {
		t.Fatalf("first = %#v", first)
	}

	// `collectedAt` moves on every sweep; that alone must not count as a change.
	again := map[string]any{}
	for k, v := range payload {
		again[k] = v
	}
	again["collectedAt"] = "2026-12-07T05:00:00.000Z"

	second := upsertOne(t, h, again)
	if second["status"] != "unchanged" {
		t.Fatalf("second = %#v", second)
	}
	if got := countMarkdown(t, storage); got != 1 {
		t.Fatalf("markdown files = %d", got)
	}
}

func TestChangedTextIsAnUpdate(t *testing.T) {
	h, _, _ := newChangeHandler(t)
	url := "https://x.com/leixlabs/status/2117528909017448957"
	upsertOne(t, h, xPayload(url, "leixlabs", "原来的内容", "2026-11-03T08:06:48.000Z", nil))

	// An edited post, or a previously truncated body now collected in full.
	result := upsertOne(t, h, xPayload(url, "leixlabs", "原来的内容，现在补上了后半段", "2026-11-03T08:06:48.000Z", nil))
	if result["status"] != "updated" {
		t.Fatalf("edited post = %#v", result)
	}
}

func TestMetricsOnlyChangeIsNotAnUpdate(t *testing.T) {
	h, storage, metrics := newChangeHandler(t)
	url := "https://x.com/leixlabs/status/2117528909017448957"

	base := xPayload(url, "leixlabs", "内容不变", "2026-11-03T08:06:48.000Z", nil)
	base["engagement"] = map[string]any{"likes": 10, "views": 100}
	if r := upsertOne(t, h, base); r["status"] != "saved" {
		t.Fatalf("first = %#v", r)
	}

	// Same post, different numbers. The content file must not be rewritten and
	// the status must not claim an update.
	bumped := xPayload(url, "leixlabs", "内容不变", "2026-11-03T08:06:48.000Z", nil)
	bumped["engagement"] = map[string]any{"likes": 25, "views": 940}
	bumped["collectedAt"] = "2026-12-07T06:00:00.000Z"

	r := upsertOne(t, h, bumped)
	if r["status"] != "unchanged" {
		t.Fatalf("metrics-only change = %#v", r)
	}
	if got := countMarkdown(t, storage); got != 1 {
		t.Fatalf("content files = %d", got)
	}
	// The numbers still land in the metrics tree.
	if got := countMarkdown(t, metrics); got != 1 {
		t.Fatalf("metrics files = %d", got)
	}
}

func TestFrontMatterThreadFieldChangeIsAnUpdate(t *testing.T) {
	h, _, _ := newChangeHandler(t)
	url := "https://x.com/leixlabs/status/2117528909017448957"

	upsertOne(t, h, xPayload(url, "leixlabs", "线程里的回复", "2026-11-03T08:06:48.000Z", nil))

	pos := 2
	r := upsertOne(t, h, xPayload(url, "leixlabs", "线程里的回复", "2026-11-03T08:06:48.000Z", &pos))
	if r["status"] != "updated" {
		t.Fatalf("thread position change = %#v", r)
	}
}
