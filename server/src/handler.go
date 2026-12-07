package main

import (
	"encoding/json"
	"log"
	"net/http"
	"time"
)

// Handler holds shared server dependencies.
type Handler struct {
	cfg       *Config
	cache     *Cache
	scheduler *Scheduler
	startAt   time.Time
}

func NewHandler(cfg *Config, cache *Cache, scheduler *Scheduler) *Handler {
	return &Handler{cfg: cfg, cache: cache, scheduler: scheduler, startAt: time.Now()}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// saveMetrics persists the operational data of an item next to the content.
// Metrics never block the content write: failures are logged only.
func (h *Handler) saveMetrics(content CollectedContent, hashID, contentRelPath string) string {
	result, err := SaveMetrics(h.cfg, content, hashID, contentRelPath)
	if err != nil {
		log.Printf("[synapse] WARNING: metrics write failed for %s: %v", hashID[:16], err)
		return ""
	}
	if result == nil {
		return ""
	}
	return result.Path
}

// resolve matches an item to an existing file. X posts match on status id, so a
// renamed account or a twitter.com / query-string variant updates the same file.
// content.URL is rewritten to the canonical permalink when it is an X status.
func (h *Handler) resolve(content *CollectedContent) (hashID, relPath string, exists bool) {
	rawURL := content.URL
	normalizeXContent(content)
	if id, path, ok := h.cache.Find(*content, rawURL); ok {
		return id, path, true
	}
	if content.URL == "" {
		return "", "", false
	}
	return hashURL(content.URL), "", false
}

func (h *Handler) remember(content CollectedContent, hashID, relPath string) {
	h.cache.Add(hashID, relPath)
	if key, ok := xIdentity(content); ok {
		h.cache.BindIdentity(key, hashID)
	}
}

// lookupURL reports whether raw is already stored. X permalinks match on the
// status id even when the screen name or host differs from the stored URL.
func (h *Handler) lookupURL(raw string) (hashID string, exists bool) {
	if id := xStatusID(raw); id != "" {
		probe := CollectedContent{Source: "X", URL: raw, StatusID: id}
		if found, _, ok := h.cache.Find(probe, raw); ok {
			return found, true
		}
	}
	if sum := hashURL(raw); h.cache.Has(sum) {
		return sum, true
	}
	if canon := canonicalXURL(raw, ""); canon != "" && canon != raw {
		if sum := hashURL(canon); h.cache.Has(sum) {
			return sum, true
		}
	}
	return "", false
}

// GET / — no auth required, serves API documentation
func (h *Handler) Index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(DocHTML))
}

// GET /health — no auth required
func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        version,
		"cache_size":     h.cache.Size(),
		"uptime_seconds": int(time.Since(h.startAt).Seconds()),
		"storage_root":   h.cfg.StorageRoot,
		"metrics_root":   h.cfg.MetricsRoot,
	})
}

// POST /collect — save a single item
func (h *Handler) Collect(w http.ResponseWriter, r *http.Request) {
	var content CollectedContent
	if err := json.NewDecoder(r.Body).Decode(&content); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	if content.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: url"})
		return
	}
	if content.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: text"})
		return
	}
	if content.Source == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: source"})
		return
	}

	hashID, _, exists := h.resolve(&content)
	if hashID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: url"})
		return
	}

	if exists {
		writeJSON(w, http.StatusConflict, map[string]any{
			"status":  "duplicate",
			"id":      hashID[:16],
			"message": "content already exists",
		})
		return
	}

	result, err := SaveContent(h.cfg, content, hashID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	h.remember(content, hashID, result.Path)
	metricsPath := h.saveMetrics(content, hashID, result.Path)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "saved",
		"id":                result.ID,
		"path":              result.Path,
		"metrics_path":      metricsPath,
		"images_downloaded": result.ImagesDownloaded,
	})
}

// BatchRequest is the body for POST /collect/batch
type BatchRequest struct {
	Items []CollectedContent `json:"items"`
}

// ItemResult is one entry in a batch response
type ItemResult struct {
	URL         string `json:"url"`
	Status      string `json:"status"`
	ID          string `json:"id,omitempty"`
	MetricsPath string `json:"metrics_path,omitempty"`
	Error       string `json:"error,omitempty"`
}

// POST /collect/batch — save multiple items
func (h *Handler) CollectBatch(w http.ResponseWriter, r *http.Request) {
	var req BatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	total := len(req.Items)
	saved, duplicates, errors := 0, 0, 0
	results := make([]ItemResult, 0, total)

	for _, content := range req.Items {
		if content.URL == "" || content.Text == "" || content.Source == "" {
			errors++
			results = append(results, ItemResult{URL: content.URL, Status: "error", Error: "missing required fields"})
			continue
		}

		rawURL := content.URL
		hashID, _, exists := h.resolve(&content)
		if hashID == "" {
			errors++
			results = append(results, ItemResult{URL: rawURL, Status: "error", Error: "missing required fields"})
			continue
		}

		if exists {
			duplicates++
			results = append(results, ItemResult{URL: content.URL, Status: "duplicate", ID: hashID[:16]})
			continue
		}

		result, err := SaveContent(h.cfg, content, hashID)
		if err != nil {
			errors++
			results = append(results, ItemResult{URL: content.URL, Status: "error", Error: err.Error()})
			continue
		}

		h.remember(content, hashID, result.Path)
		metricsPath := h.saveMetrics(content, hashID, result.Path)
		saved++
		results = append(results, ItemResult{URL: content.URL, Status: "saved", ID: result.ID, MetricsPath: metricsPath})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":      total,
		"saved":      saved,
		"duplicates": duplicates,
		"errors":     errors,
		"results":    results,
	})
}

// GET /check?url=<encoded-url>
func (h *Handler) Check(w http.ResponseWriter, r *http.Request) {
	url := r.URL.Query().Get("url")
	if url == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing url parameter"})
		return
	}

	hashID, exists := h.lookupURL(url)

	resp := map[string]any{"exists": exists}
	if exists {
		resp["id"] = hashID[:16]
	}
	writeJSON(w, http.StatusOK, resp)
}

// CheckBatchRequest is the body for POST /check/batch
type CheckBatchRequest struct {
	URLs []string `json:"urls"`
}

// POST /check/batch
func (h *Handler) CheckBatch(w http.ResponseWriter, r *http.Request) {
	var req CheckBatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	existing := make([]string, 0)
	for _, url := range req.URLs {
		if url == "" {
			continue
		}
		if _, ok := h.lookupURL(url); ok {
			existing = append(existing, url)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"existing": existing})
}

// POST /upsert — create or fully overwrite a single item
func (h *Handler) Upsert(w http.ResponseWriter, r *http.Request) {
	var content CollectedContent
	if err := json.NewDecoder(r.Body).Decode(&content); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	if content.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: url"})
		return
	}
	if content.Text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: text"})
		return
	}
	if content.Source == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: source"})
		return
	}

	hashID, relPath, exists := h.resolve(&content)
	if hashID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing required field: url"})
		return
	}

	if exists {
		preserveThreadFields(h.cfg.StorageRoot, relPath, &content)

		// Identical content is left alone; only metrics may have moved.
		if contentUnchanged(h.cfg.StorageRoot, relPath, renderContentMarkdown(h.cfg, content, hashID, relPath)) {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":            "unchanged",
				"id":                hashID[:16],
				"path":              relPath,
				"metrics_path":      h.saveMetrics(content, hashID, relPath),
				"images_downloaded": 0,
			})
			return
		}

		result, err := UpdateContent(h.cfg, content, hashID, relPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		h.remember(content, hashID, result.Path)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":            "updated",
			"id":                result.ID,
			"path":              result.Path,
			"metrics_path":      h.saveMetrics(content, hashID, result.Path),
			"images_downloaded": result.ImagesDownloaded,
		})
		return
	}

	result, err := SaveContent(h.cfg, content, hashID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	h.remember(content, hashID, result.Path)
	metricsPath := h.saveMetrics(content, hashID, result.Path)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "saved",
		"id":                result.ID,
		"path":              result.Path,
		"metrics_path":      metricsPath,
		"images_downloaded": result.ImagesDownloaded,
	})
}

// UpsertItemResult is one entry in an upsert batch response.
//
// Status "unchanged" means the post was already stored with identical content;
// only its metrics may have moved. Metrics changes are not content changes, so
// they are reported separately from "updated".
type UpsertItemResult struct {
	URL         string `json:"url"`
	Status      string `json:"status"` // "saved", "updated", "unchanged", "error"
	ID          string `json:"id,omitempty"`
	MetricsPath string `json:"metrics_path,omitempty"`
	Error       string `json:"error,omitempty"`
}

// POST /upsert/batch — create or overwrite multiple items
func (h *Handler) UpsertBatch(w http.ResponseWriter, r *http.Request) {
	var req BatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	total := len(req.Items)
	saved, updated, unchanged, errors := 0, 0, 0, 0
	results := make([]UpsertItemResult, 0, total)

	for _, content := range req.Items {
		if content.URL == "" || content.Text == "" || content.Source == "" {
			errors++
			results = append(results, UpsertItemResult{URL: content.URL, Status: "error", Error: "missing required fields"})
			continue
		}

		rawURL := content.URL
		hashID, relPath, exists := h.resolve(&content)
		if hashID == "" {
			errors++
			results = append(results, UpsertItemResult{URL: rawURL, Status: "error", Error: "missing required fields"})
			continue
		}

		if exists {
			preserveThreadFields(h.cfg.StorageRoot, relPath, &content)

			// A post that has not changed must not be rewritten: the file's
			// mtime, the site build, and the collection log all stay quiet.
			// Metrics are saved regardless, because they live in their own tree
			// and a metrics-only change is not a content update.
			if contentUnchanged(h.cfg.StorageRoot, relPath, renderContentMarkdown(h.cfg, content, hashID, relPath)) {
				metricsPath := h.saveMetrics(content, hashID, relPath)
				unchanged++
				results = append(results, UpsertItemResult{
					URL:         content.URL,
					Status:      "unchanged",
					ID:          hashID[:16],
					MetricsPath: metricsPath,
				})
				continue
			}

			result, err := UpdateContent(h.cfg, content, hashID, relPath)
			if err != nil {
				errors++
				results = append(results, UpsertItemResult{URL: content.URL, Status: "error", Error: err.Error()})
				continue
			}
			h.remember(content, hashID, result.Path)
			updated++
			results = append(results, UpsertItemResult{URL: content.URL, Status: "updated", ID: result.ID, MetricsPath: h.saveMetrics(content, hashID, result.Path)})
			continue
		}

		result, err := SaveContent(h.cfg, content, hashID)
		if err != nil {
			errors++
			results = append(results, UpsertItemResult{URL: content.URL, Status: "error", Error: err.Error()})
			continue
		}

		h.remember(content, hashID, result.Path)
		metricsPath := h.saveMetrics(content, hashID, result.Path)
		saved++
		results = append(results, UpsertItemResult{URL: content.URL, Status: "saved", ID: result.ID, MetricsPath: metricsPath})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"total":     total,
		"saved":     saved,
		"updated":   updated,
		"unchanged": unchanged,
		"errors":    errors,
		"results":   results,
	})
}

// GET /stats
func (h *Handler) Stats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"total":        h.cache.Size(),
		"cache_size":   h.cache.Size(),
		"storage_root": h.cfg.StorageRoot,
	})
}

// GET /tasks
func (h *Handler) GetTasks(w http.ResponseWriter, r *http.Request) {
	tasks := h.scheduler.GetTasks()
	writeJSON(w, http.StatusOK, map[string]any{
		"tasks": tasks,
	})
}

// GET /tasks/trigger — run all enabled tasks immediately
func (h *Handler) TasksTrigger(w http.ResponseWriter, r *http.Request) {
	count := h.scheduler.TriggerAll()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "triggered",
		"tasks_triggered": count,
	})
}

// POST /tasks
func (h *Handler) SaveTasks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tasks []URLTask `json:"tasks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}

	if err := h.scheduler.SaveTasks(req.Tasks); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}
