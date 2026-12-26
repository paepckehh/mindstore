package store

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"

	"paepcke.de/mindstore/internal/filestore"
)

const MaxRoots, MaxChildren, MaxDepth = 255, 255, 255

type Kind uint8

const (
	KindPlain    Kind = 0
	KindBookmark Kind = 1
	KindMarkdown Kind = 2
	KindPDF      Kind = 3
	KindOffice   Kind = 4
)

type Sum = filestore.Sum

type Space struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
}

type Bookmark struct {
	URL       string    `json:"url"`
	CheckedAt time.Time `json:"checked_at"`
	Favicon   Sum       `json:"favicon_hash"`
}

type Node struct {
	ID         uuid.UUID `json:"id"`
	Space      uuid.UUID `json:"space_id"`
	Parent     uuid.UUID `json:"parent_id"`
	Pos        uint16    `json:"pos"`
	Depth      uint16    `json:"depth"`
	ChildCount uint16    `json:"child_count"`
	Kind       Kind      `json:"kind"`
	Title      string    `json:"title"`
	Subtitle   string    `json:"subtitle"`
	Content    Sum       `json:"content_hash"`
	HasIndex   bool      `json:"-"`
	Bookmark   *Bookmark `json:"bookmark,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	CreatedBy  string    `json:"created_by"`
	UpdatedBy  string    `json:"updated_by"`
}

type TrashItem struct {
	ID            uuid.UUID  `json:"id"`
	Space         uuid.UUID  `json:"space_id"`
	Parent        uuid.UUID  `json:"parent_id"`
	Pos           uint16     `json:"pos"`
	DeletedAt     time.Time  `json:"deleted_at"`
	DeletedBy     string     `json:"deleted_by"`
	SubtreeCount  int        `json:"subtree_count"`
	RootTitle     string     `json:"root_title"`
	RootKind      Kind       `json:"root_kind"`
	ACL           []ACLEntry `json:"-"`
	RootCreatedBy string     `json:"-"`
}

type Change struct {
	Type         string
	Node         *Node
	Nodes        []*Node
	Space        *Space
	SpaceID      uuid.UUID
	NodeID       uuid.UUID
	ParentID     uuid.UUID
	TrashID      uuid.UUID
	SubtreeCount int
	DeletedIDs   []uuid.UUID
}

var (
	ErrNotFound   = errors.New("not found")
	ErrLimit      = errors.New("limit reached")
	ErrConflict   = errors.New("conflict")
	ErrValidation = errors.New("validation failed")
	ErrCycle      = errors.New("cycle detected")
	ErrClosed     = errors.New("store closed")
	ErrForbidden  = errors.New("forbidden")
)

func ValidateActor(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return fmt.Errorf("%w: actor required", ErrValidation)
	}
	if v == "system" {
		return nil
	}
	addr, err := mail.ParseAddress(v)
	if err != nil || !strings.Contains(addr.Address, "@") {
		return fmt.Errorf("%w: invalid actor email", ErrValidation)
	}
	return nil
}
