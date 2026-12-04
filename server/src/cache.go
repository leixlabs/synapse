package main

import (
	"bufio"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// Cache is a thread-safe in-memory map of hash IDs to relative file paths for upsert support.
// identities maps a durable key (x-status:<id> for X posts) to the hash ID of the
// file that should be updated. URL hashes stay as a fallback for items that have
// no status id and for files written before status ids were stored.
type Cache struct {
	mu         sync.RWMutex
	items      map[string]string // hashID → relative path from storageRoot
	identities map[string]string // durable key → hashID of the keeper file
}

func NewCache() *Cache {
	return &Cache{
		items:      make(map[string]string),
		identities: make(map[string]string),
	}
}

func (c *Cache) Has(hashID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.items[hashID]
	return ok
}

// GetPath returns the relative path for a given hashID, or "" if not found.
func (c *Cache) GetPath(hashID string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.items[hashID]
}

func (c *Cache) Add(hashID, relPath string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items[hashID] = relPath
}

// BindIdentity points a durable key at hashID. An existing binding is kept so a
// second file for the same X status cannot steal the keeper out from under an upsert.
func (c *Cache) BindIdentity(identity, hashID string) {
	if identity == "" || hashID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.identities[identity]; ok && cur != "" && cur != hashID {
		return
	}
	c.identities[identity] = hashID
}

// Find resolves an item to an existing file. X posts match on status id first,
// then on the hash of the canonical URL and the raw URL the client sent.
func (c *Cache) Find(content CollectedContent, rawURL string) (hashID, relPath string, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if key, has := xIdentity(content); has {
		if id, found := c.identities[key]; found {
			if path, exists := c.items[id]; exists && path != "" {
				return id, path, true
			}
		}
	}
	seen := map[string]struct{}{}
	for _, candidate := range []string{content.URL, rawURL} {
		if candidate == "" {
			continue
		}
		if _, dup := seen[candidate]; dup {
			continue
		}
		seen[candidate] = struct{}{}
		sum := hashURL(candidate)
		if path, exists := c.items[sum]; exists && path != "" {
			return sum, path, true
		}
	}
	return "", "", false
}

func (c *Cache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.items)
}

type scannedFile struct {
	hashID      string
	relPath     string
	identity    string
	collectedAt string
}

// BuildFromDisk walks storageRoot, extracts hash_id from every .md front matter,
// and populates the cache with hash → relative path mappings.
func (c *Cache) BuildFromDisk(storageRoot string) (int, error) {
	var files []string
	err := filepath.Walk(storageRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // skip unreadable paths
		}
		if info.IsDir() {
			if info.Name() == ".dedupe-archive" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".md") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	numWorkers := runtime.NumCPU()
	if numWorkers > 4 {
		numWorkers = 4
	}
	if len(files) == 0 {
		return 0, nil
	}

	jobs := make(chan string, len(files))
	for _, f := range files {
		jobs <- f
	}
	close(jobs)

	var count int64
	var mu sync.Mutex
	var collected []scannedFile
	var wg sync.WaitGroup

	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var local []scannedFile
			for path := range jobs {
				scalars, readErr := readFrontScalars(path)
				if readErr != nil || scalars == nil {
					continue
				}
				hashID := scalars["hash_id"]
				if hashID == "" {
					continue
				}
				relPath, relErr := filepath.Rel(storageRoot, path)
				if relErr != nil {
					relPath = path
				}
				relPath = filepath.ToSlash(relPath)
				local = append(local, scannedFile{
					hashID:      hashID,
					relPath:     relPath,
					identity:    identityFromScalars(scalars),
					collectedAt: scalars["collected_at"],
				})
				atomic.AddInt64(&count, 1)
			}
			mu.Lock()
			collected = append(collected, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()

	keepers := map[string]scannedFile{}
	c.mu.Lock()
	for _, p := range collected {
		c.items[p.hashID] = p.relPath
		if p.identity == "" {
			continue
		}
		if cur, ok := keepers[p.identity]; ok {
			keepers[p.identity] = preferKeeper(cur, p)
			continue
		}
		keepers[p.identity] = p
	}
	for key, keeper := range keepers {
		c.identities[key] = keeper.hashID
	}
	c.mu.Unlock()

	return int(count), nil
}

// identityFromScalars returns the X status-id key stored in a content file.
// Older files have no status_id field; the id is parsed from url.
func identityFromScalars(scalars map[string]string) string {
	if scalars == nil {
		return ""
	}
	source := scalars["source"]
	if source != "" && !isXSource(source) {
		return ""
	}
	id := cleanStatusID(scalars["status_id"])
	if id == "" {
		id = xStatusID(scalars["url"])
	}
	if id == "" && isXSource(source) {
		if u, err := url.Parse(scalars["url"]); err == nil {
			id = statusIDFromPath(u.Path)
		}
	}
	if id == "" {
		return ""
	}
	return "x-status:" + id
}

// preferKeeper chooses the file an upsert should update when two files share
// a status id. The earliest collection wins so the published id stays put.
// A readable filename wins over the hash-suffixed collision copy.
func preferKeeper(a, b scannedFile) scannedFile {
	switch {
	case a.collectedAt != "" && b.collectedAt != "":
		if a.collectedAt != b.collectedAt {
			if a.collectedAt < b.collectedAt {
				return a
			}
			return b
		}
	case a.collectedAt != "" && b.collectedAt == "":
		return a
	case b.collectedAt != "" && a.collectedAt == "":
		return b
	}
	aSuffixed := hashSuffixRe.MatchString(filepath.Base(a.relPath))
	bSuffixed := hashSuffixRe.MatchString(filepath.Base(b.relPath))
	if aSuffixed != bSuffixed {
		if aSuffixed {
			return b
		}
		return a
	}
	if a.relPath <= b.relPath {
		return a
	}
	return b
}

// extractHashIDFromFile reads only the YAML front matter of a .md file
// and returns the value of hash_id if present.
func extractHashIDFromFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNum := 0
	inFrontMatter := false

	for scanner.Scan() {
		line := scanner.Text()
		lineNum++

		if lineNum == 1 {
			if line == "---" {
				inFrontMatter = true
				continue
			}
			return "" // no front matter
		}

		if inFrontMatter {
			if line == "---" {
				break
			}
			if strings.HasPrefix(line, "hash_id:") {
				val := strings.TrimSpace(strings.TrimPrefix(line, "hash_id:"))
				val = strings.Trim(val, `"'`)
				return val
			}
		}
	}
	return ""
}
