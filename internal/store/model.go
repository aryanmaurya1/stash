// Package store manages Stash's SQLite database, AES-256-GCM encrypted text and metadata,
// chunk-encrypted file/bundle blobs, cached thumbnails, sessions, shares, backups, and secret rotation.
package store

import (
	"errors"
	"io"
	"time"

	"stash/internal/media"
)

// ErrDamaged means an item's text cannot be decrypted. Such items are listed so they can be found and
// deleted, but nothing else can be done with them.
var ErrDamaged = errors.New("this item is damaged and cannot be decrypted; it can only be deleted")

// Item type identifiers persisted in SQLite.
const (
	TypeSnippet = "snippet"
	TypeNote    = "note"
	TypeFile    = "file"
	TypeBundle  = "bundle"
	TypeSecret  = "secret"
)

// Smart file section identifiers re-exported for filter queries.
const (
	SectionImage    = media.SectionImage
	SectionDocument = media.SectionDocument
	SectionMedia    = media.SectionMedia
	SectionArchive  = media.SectionArchive
)

// ReadAtSeekCloser combines streaming reads, HTTP Range seeking, and archive/zip random access.
type ReadAtSeekCloser interface {
	io.ReadSeekCloser
	io.ReaderAt
}

// ItemFile describes one encrypted file inside a multi-file bundle card.
type ItemFile struct {
	ID       int64  `json:"id"`
	Ord      int    `json:"ord"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	BlobName string `json:"-"`
}

// Item represents a vault card (snippet, note, secret, single file, or multi-file bundle).
type Item struct {
	ID            int64
	Type          string
	Title         string
	Filename      string
	Size          int64
	Body          string // decrypted plaintext (snippet/note/secret)
	BlobName      string
	Files         []ItemFile
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ExpiresAt     time.Time // zero if no expiry
	BurnAfterRead bool
	Tags          []string
	Pinned        bool
	Damaged       bool // Body could not be decrypted; see ErrDamaged
}

// ItemOpts configures optional lifecycle and tag metadata on item creation.
type ItemOpts struct {
	ExpiresAt     time.Time
	BurnAfterRead bool
	Tags          []string
}

// EditOpts configures optional metadata mutations when updating an existing item.
type EditOpts struct {
	Tags          []string
	HasTags       bool
	ExpiresAt     time.Time
	UpdateExpiry  bool
	BurnAfterRead bool
	UpdateBurn    bool
}

// ListFilter specifies feed filtering, search, sorting, and pagination parameters.
type ListFilter struct {
	Type   string
	Q      string
	Tag    string
	Sort   string // "newest" (default), "oldest", "updated", "largest", "title"
	Limit  int
	Offset int
}

// TagCount pairs a normalized tag name with its active item count.
type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// TypeCounts holds card counts per primary item type and smart file section.
type TypeCounts struct {
	All       int `json:"all"`
	Snippets  int `json:"snippets"`
	Notes     int `json:"notes"`
	Images    int `json:"images"`
	Documents int `json:"documents"`
	Media     int `json:"media"`
	Archives  int `json:"archives"`
	Files     int `json:"files"`
	Secrets   int `json:"secrets"`
}

func (c *TypeCounts) addSection(sec string) {
	switch sec {
	case SectionImage:
		c.Images++
	case SectionDocument:
		c.Documents++
	case SectionMedia:
		c.Media++
	case SectionArchive:
		c.Archives++
	}
}

func (c *TypeCounts) add(typ, filename string, bundleFiles []string) {
	c.All++
	switch typ {
	case TypeSnippet:
		c.Snippets++
	case TypeNote:
		c.Notes++
	case TypeSecret:
		c.Secrets++
	case TypeFile:
		c.Files++
		c.addSection(media.FileSection(filename))
	case TypeBundle:
		c.Files++
		seen := map[string]bool{}
		for _, fn := range bundleFiles {
			sec := media.FileSection(fn)
			if sec != "" && !seen[sec] {
				seen[sec] = true
				c.addSection(sec)
			}
		}
	}
}

// ZipEntry describes one entry inside an encrypted .zip archive.
type ZipEntry struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Compressed int64  `json:"compressed"`
	IsDir      bool   `json:"is_dir"`
	ModTime    string `json:"mod_time"`
}

// Share describes an active scoped capability link (/s/{token}).
type Share struct {
	ID        int64     `json:"id"`
	ItemID    int64     `json:"item_id"`
	ItemTitle string    `json:"item_title"`
	ItemType  string    `json:"item_type"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxViews  int       `json:"max_views"`
	Views     int       `json:"views"`
	CreatedAt time.Time `json:"created_at"`
}

// SessionInfo describes an active authenticated browser session.
type SessionInfo struct {
	ID        string `json:"id"`
	User      string `json:"user"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"`
	Current   bool   `json:"current"`
}

// VaultStats summarizes item counts, encrypted disk usage, sessions, and shares.
type VaultStats struct {
	All            int   `json:"all"`
	Snippets       int   `json:"snippets"`
	Notes          int   `json:"notes"`
	Files          int   `json:"files"`
	Secrets        int   `json:"secrets"`
	DBBytes        int64 `json:"db_bytes"`
	BlobBytes      int64 `json:"blob_bytes"`
	BlobCount      int   `json:"blob_count"`
	ActiveSessions int   `json:"active_sessions"`
	ActiveShares   int   `json:"active_shares"`
}
