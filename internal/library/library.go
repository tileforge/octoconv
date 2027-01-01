// Package library stores durable copies separately from expiring job objects.
// A bounded, conditionally written index is the publication boundary. Readers
// never see incomplete copies and writers never accept a caller-supplied key.
package library

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxBytes      = 100 << 20
	MaxEntries    = 1000
	MaxIndexBytes = 2 << 20
	PageSize      = 50
	Folder        = "folder"
	Upload        = "upload"
	Source        = "source"
	Result        = "result"
)

var (
	ErrConflict  = errors.New("library changed")
	ErrMissing   = errors.New("library item unavailable")
	ErrInvalid   = errors.New("invalid library entry")
	ErrFull      = errors.New("library is full")
	ErrNotEmpty  = errors.New("folder is not empty")
	ErrDuplicate = errors.New("folder already exists")
)

type Store interface {
	ReadLibraryIndex(context.Context, uuid.UUID) ([]byte, string, error)
	WriteLibraryIndex(context.Context, uuid.UUID, []byte, string) (bool, error)
	Remove(context.Context, string) error
	ObjectSize(context.Context, string) (int64, error)
	Download(context.Context, string) (io.ReadCloser, error)
	Copy(context.Context, string, string) error
}

type Entry struct {
	Matched  bool      `json:"-"`
	ID       string    `json:"id"`
	Version  string    `json:"version"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	FolderID string    `json:"folder_id"`
	Favorite bool      `json:"favorite"`
	Format   string    `json:"format,omitempty"`
	Size     int64     `json:"size_bytes"`
	Created  time.Time `json:"created_at"`
}
type Page struct {
	Files     []Entry `json:"files"`
	Folders   []Entry `json:"folders"`
	Total     int     `json:"total"`
	Count     int     `json:"count"`
	Favorites int     `json:"favorites"`
	Bytes     int64   `json:"bytes"`
	Limit     int     `json:"limit"`
}
type Filter struct {
	FolderID, Search string
	Favorites        bool
	Offset           int
}
type catalog struct {
	Rules   []Rule           `json:"rules,omitempty"`
	Runs    []Run            `json:"runs,omitempty"`
	Schema  int              `json:"schema"`
	Entries map[string]Entry `json:"entries"`
	// A reservation is not visible to readers. Failed copies and deletes
	// remain recoverable across process crashes and concurrent requests.
	Pending map[string]time.Time `json:"pending"`
}

type Library struct {
	Store    Store
	Client   uuid.UUID
	ReadOnly bool
}

func (l Library) Key(id string) string {
	return "library/" + l.Client.String() + "/" + id
}

func ValidName(name string) bool {
	return name != "" && len(name) <= 255 && utf8.ValidString(name) && name == strings.TrimSpace(name) &&
		name != "." && name != ".." && !strings.ContainsAny(name, "/\\") &&
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control) }) < 0
}

func (l Library) read(ctx context.Context) (catalog, string, error) {
	return l.readCatalog(ctx, false)
}

func (l Library) readCatalog(ctx context.Context, strict bool) (catalog, string, error) {
	data, etag, err := l.Store.ReadLibraryIndex(ctx, l.Client)
	if err != nil {
		return catalog{}, "", err
	}
	if etag == "" && len(data) == 0 {
		return catalog{Schema: 1, Entries: make(map[string]Entry), Pending: make(map[string]time.Time)}, "", nil
	}
	var c catalog
	if strict {
		// Reject duplicate object keys, unknown fields and invalid UTF-8 before
		// interpreting an index as the complete set of files to retain.
		err = jsonv2.Unmarshal(data, &c, jsonv2.RejectUnknownMembers(true))
	} else {
		err = json.Unmarshal(data, &c)
	}
	if etag == "" || err != nil || (c.Schema != 1 && c.Schema != 2) || c.Entries == nil || c.Pending == nil {
		return catalog{}, "", errors.New("invalid library index")
	}
	for id, e := range c.Entries {
		if uuid.Validate(id) != nil || id != e.ID || !ValidName(e.Name) || e.Size < 0 || e.Size > MaxBytes {
			return catalog{}, "", errors.New("invalid library record")
		}
	}
	return c, etag, nil
}

// CAS retries only pure metadata changes. The copy or upload runs once.
func (l Library) change(ctx context.Context, fn func(*catalog) error) error {
	if l.ReadOnly {
		return ErrMissing
	}
	for range 6 {
		c, etag, err := l.read(ctx)
		if err != nil {
			return err
		}
		if err = fn(&c); err != nil {
			return err
		}
		if len(c.Entries)+len(c.Pending) > MaxEntries {
			return ErrFull
		}
		data, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if len(data) > MaxIndexBytes {
			return ErrFull
		}
		ok, err := l.Store.WriteLibraryIndex(ctx, l.Client, data, etag)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrConflict
}

func (l Library) visible(e Entry) bool {
	return !l.ReadOnly || e.Kind == Result || e.Kind == Folder
}

func (l Library) File(ctx context.Context, id string) (Entry, error) {
	c, _, err := l.read(ctx)
	if err != nil {
		return Entry{}, err
	}
	e, ok := c.Entries[id]
	if !ok || e.Kind == Folder || !l.visible(e) {
		return Entry{}, ErrMissing
	}
	return e, nil
}

func (l Library) List(ctx context.Context, f Filter) (Page, error) {
	c, _, err := l.read(ctx)
	if err != nil {
		return Page{}, err
	}
	if f.FolderID != "" && c.Entries[f.FolderID].Kind != Folder {
		return Page{}, ErrMissing
	}
	p := Page{Folders: []Entry{}, Files: []Entry{}, Limit: PageSize}
	term := strings.ToLower(strings.TrimSpace(f.Search))
	for _, e := range c.Entries {
		if !l.visible(e) {
			continue
		}
		if e.Kind == Folder {
			p.Folders = append(p.Folders, e)
			continue
		}
		p.Count++
		p.Bytes += e.Size
		if e.Favorite {
			p.Favorites++
		}
		if f.FolderID != "" && e.FolderID != f.FolderID || f.Favorites && !e.Favorite || !strings.Contains(strings.ToLower(e.Name), term) {
			continue
		}
		p.Files = append(p.Files, e)
	}
	sort.Slice(p.Folders, func(i, j int) bool { return strings.ToLower(p.Folders[i].Name) < strings.ToLower(p.Folders[j].Name) })
	sort.Slice(p.Files, func(i, j int) bool {
		a, b := p.Files[i], p.Files[j]
		if a.Created.Equal(b.Created) {
			return a.ID > b.ID
		}
		return a.Created.After(b.Created)
	})
	p.Total = len(p.Files)
	start := min(max(0, f.Offset), p.Total)
	p.Files = p.Files[start:min(start+PageSize, p.Total)]
	return p, nil
}

func (c catalog) put(e Entry) error {
	if !ValidName(e.Name) {
		return ErrInvalid
	}
	if e.Kind == Folder {
		if e.Favorite || e.FolderID != "" {
			return ErrInvalid
		}
		for _, other := range c.Entries {
			if other.Kind == Folder && other.ID != e.ID && strings.EqualFold(other.Name, e.Name) {
				return ErrDuplicate
			}
		}
	} else if e.FolderID != "" && c.Entries[e.FolderID].Kind != Folder {
		return ErrMissing
	}
	c.Entries[e.ID] = e
	return nil
}

func (l Library) CreateFolder(ctx context.Context, name string) (Entry, error) {
	e := Entry{ID: uuid.NewString(), Version: uuid.NewString(), Name: name, Kind: Folder, Created: time.Now().UTC()}
	err := l.change(ctx, func(c *catalog) error { return c.put(e) })
	return e, err
}

func (l Library) Update(ctx context.Context, id, version, name, folder string, favorite bool) (Entry, error) {
	var updated Entry
	err := l.change(ctx, func(c *catalog) error {
		e, ok := c.Entries[id]
		if !ok {
			return ErrMissing
		}
		if e.Version != version {
			return ErrConflict
		}
		if e.Kind != Folder && !strings.EqualFold(path.Ext(name), path.Ext(e.Name)) {
			return ErrInvalid
		}
		moved := e.Kind != Folder && e.FolderID != folder && folder != ""
		e.Name, e.FolderID, e.Favorite, e.Version = name, folder, favorite, uuid.NewString()
		if err := c.put(e); err != nil {
			return err
		}
		if moved {
			e.Matched = c.emit(e, Moved)
		}
		updated = e
		return nil
	})
	return updated, err
}

// Reclaim a bounded number of abandoned writes on the next mutation. A
// reservation outlives the request deadline. File IDs are never reused.
func (l Library) Reclaim(ctx context.Context) {
	if l.ReadOnly {
		return
	}
	c, _, err := l.read(ctx)
	if err != nil {
		return
	}
	n := 0
	for id, until := range c.Pending {
		if time.Now().Before(until) || uuid.Validate(id) != nil || c.Entries[id].ID != "" {
			continue
		}
		l.discard(ctx, id)
		n++
		if n == 4 {
			break
		}
	}
}

func (l Library) discard(ctx context.Context, id string) {
	if l.Store.Remove(ctx, l.Key(id)) != nil {
		return
	}
	_ = l.change(ctx, func(c *catalog) error { delete(c.Pending, id); return nil })
}

func (l Library) Delete(ctx context.Context, id, version string) error {
	file := false
	err := l.change(ctx, func(c *catalog) error {
		e, ok := c.Entries[id]
		if !ok {
			return ErrMissing
		}
		if e.Version != version {
			return ErrConflict
		}
		if e.Kind == Folder {
			for _, rule := range c.Rules {
				if rule.FolderID == id {
					return ErrFolderUsed
				}
			}
			for _, other := range c.Entries {
				if other.FolderID == id {
					return ErrNotEmpty
				}
			}
		} else {
			file = true
			c.Pending[id] = time.Now().UTC()
		}
		delete(c.Entries, id)
		return nil
	})
	if err == nil && file {
		l.discard(ctx, id)
	}
	return err
}

// Add publishes the immutable object only after a successful write and size
// check. An ambiguous final index write must never delete a committed object.
func (l Library) Add(ctx context.Context, e Entry, write func(string) error) (Entry, error) {
	if e.Size <= 0 || e.Size > MaxBytes || !ValidName(e.Name) || len(e.Format) > 32 ||
		(e.Kind != Source && e.Kind != Result && e.Kind != Upload) {
		return Entry{}, ErrInvalid
	}
	e.ID, e.Version, e.Created = uuid.NewString(), uuid.NewString(), time.Now().UTC()
	err := l.change(ctx, func(c *catalog) error {
		if e.FolderID != "" && c.Entries[e.FolderID].Kind != Folder {
			return ErrMissing
		}
		c.Pending[e.ID] = e.Created.Add(10 * time.Minute)
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	key := l.Key(e.ID)
	if err = write(key); err != nil {
		l.discard(ctx, e.ID)
		return Entry{}, err
	}
	size, err := l.Store.ObjectSize(ctx, key)
	if err != nil || size != e.Size {
		l.discard(ctx, e.ID)
		return Entry{}, fmt.Errorf("library object size mismatch")
	}
	err = l.change(ctx, func(c *catalog) error {
		if _, ok := c.Pending[e.ID]; !ok {
			return ErrConflict
		}
		delete(c.Pending, e.ID)
		if err := c.put(e); err != nil {
			return err
		}
		e.Matched = c.emit(e, e.Kind)
		return nil
	})
	return e, err
}

// Snapshot returns all visible files from a single catalog generation.
// Reconciliation may drop missing files, so reject the entire snapshot
// when even one entry cannot be represented faithfully.
func (l Library) Snapshot(ctx context.Context) (map[string]Entry, error) {
	c, _, err := l.readCatalog(ctx, true)
	if err != nil {
		return nil, err
	}
	if len(c.Entries)+len(c.Pending) > MaxEntries {
		return nil, ErrFull
	}
	files := make(map[string]Entry, len(c.Entries))
	for id, e := range c.Entries {
		if !catalogID(id) || !catalogID(e.Version) || (e.FolderID != "" && c.Entries[e.FolderID].Kind != Folder) {
			return nil, ErrInvalid
		}
		if e.Kind == Folder {
			continue
		}
		if e.Size == 0 || (e.Kind != Upload && e.Kind != Source && e.Kind != Result) {
			return nil, ErrInvalid
		}
		if l.visible(e) {
			files[id] = e
		}
	}
	return files, nil
}

func catalogID(text string) bool {
	id, err := uuid.Parse(text)
	return err == nil && id != uuid.Nil && id.String() == text
}
