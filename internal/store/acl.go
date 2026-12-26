package store

import (
	"encoding/json"
	"fmt"
	"net/mail"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type Permission uint8

const (
	PermNone Permission = iota
	PermView
	PermModify
	PermAdmin
)

func (p Permission) String() string {
	switch p {
	case PermView:
		return "view"
	case PermModify:
		return "modify"
	case PermAdmin:
		return "admin"
	default:
		return "none"
	}
}

func ParsePermission(v string) (Permission, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "view":
		return PermView, nil
	case "modify":
		return PermModify, nil
	case "admin":
		return PermAdmin, nil
	default:
		return PermNone, fmt.Errorf("%w: invalid permission %q", ErrValidation, v)
	}
}

func (p Permission) MarshalJSON() ([]byte, error) { return json.Marshal(p.String()) }

func (p *Permission) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		v, err := ParsePermission(s)
		if err != nil && strings.TrimSpace(s) != "none" {
			return err
		}
		*p = v
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	if n < int(PermNone) || n > int(PermAdmin) {
		return fmt.Errorf("%w: invalid permission %d", ErrValidation, n)
	}
	*p = Permission(n)
	return nil
}

const (
	PrincipalPublic        = "public"
	PrincipalAuthenticated = "authenticated"
	principalUserPrefix    = "user:"
	principalListPrefix    = "list:"
)

type ACLEntry struct {
	NodeID     uuid.UUID  `json:"node_id,omitempty"`
	Principal  string     `json:"principal"`
	Permission Permission `json:"permission"`
	GrantedBy  string     `json:"granted_by,omitempty"`
	GrantedAt  time.Time  `json:"granted_at,omitempty"`
}

type UserList struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Members   []string  `json:"members"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

type listSnapshot struct {
	ByID    map[uuid.UUID]*UserList
	Ordered []*UserList
}

func (ls *listSnapshot) member(listID uuid.UUID, email string) bool {
	if ls == nil || email == "" {
		return false
	}
	l := ls.ByID[listID]
	if l == nil {
		return false
	}
	email = strings.ToLower(strings.TrimSpace(email))
	for _, m := range l.Members {
		if m == email {
			return true
		}
	}
	return false
}

func NormalizeEmail(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", fmt.Errorf("%w: email required", ErrValidation)
	}
	if len(v) > 320 {
		return "", fmt.Errorf("%w: email too long", ErrValidation)
	}
	addr, err := mail.ParseAddress(v)
	if err != nil || !strings.Contains(addr.Address, "@") {
		return "", fmt.Errorf("%w: invalid email", ErrValidation)
	}
	return strings.ToLower(strings.TrimSpace(addr.Address)), nil
}

func NormalizePrincipal(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	switch {
	case v == PrincipalPublic, v == PrincipalAuthenticated:
		return v, nil
	case strings.HasPrefix(v, principalUserPrefix):
		email, err := NormalizeEmail(strings.TrimPrefix(v, principalUserPrefix))
		if err != nil {
			return "", fmt.Errorf("%w: invalid user principal", ErrValidation)
		}
		return principalUserPrefix + email, nil
	case strings.HasPrefix(v, principalListPrefix):
		id, err := uuid.Parse(strings.TrimPrefix(v, principalListPrefix))
		if err != nil || id == uuid.Nil {
			return "", fmt.Errorf("%w: invalid list principal", ErrValidation)
		}
		return principalListPrefix + id.String(), nil
	default:
		return "", fmt.Errorf("%w: unknown principal %q", ErrValidation, raw)
	}
}

func ValidateListName(name string) (string, error) {
	name = strings.TrimSpace(name)
	n := utf8.RuneCountInString(name)
	if n < 1 || n > 128 {
		return "", fmt.Errorf("%w: list name length 1..128", ErrValidation)
	}
	return name, nil
}

func NormalizeListMembers(members []string) ([]string, error) {
	if len(members) > 10000 {
		return nil, fmt.Errorf("%w: too many list members", ErrValidation)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(members))
	for _, raw := range members {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		email, err := NormalizeEmail(raw)
		if err != nil {
			return nil, err
		}
		if seen[email] {
			continue
		}
		seen[email] = true
		out = append(out, email)
	}
	sort.Strings(out)
	return out, nil
}

func NormalizeACL(entries []ACLEntry) ([]ACLEntry, error) {
	seen := map[string]bool{}
	out := make([]ACLEntry, 0, len(entries))
	for _, e := range entries {
		principal, err := NormalizePrincipal(e.Principal)
		if err != nil {
			return nil, err
		}
		if e.Permission < PermView || e.Permission > PermAdmin {
			return nil, fmt.Errorf("%w: permission out of range", ErrValidation)
		}
		if seen[principal] {
			return nil, fmt.Errorf("%w: duplicate principal %q", ErrValidation, principal)
		}
		seen[principal] = true
		e.Principal = principal
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Principal < out[j].Principal })
	return out, nil
}

func EvalACL(entries []ACLEntry, rootCreator, actor string, admin bool, lists *listSnapshot) Permission {
	if admin {
		return PermAdmin
	}
	actor = strings.ToLower(strings.TrimSpace(actor))
	perm := PermNone
	for _, e := range entries {
		match := false
		switch {
		case e.Principal == PrincipalPublic:
			match = true
		case e.Principal == PrincipalAuthenticated:
			match = actor != ""
		case strings.HasPrefix(e.Principal, principalUserPrefix):
			match = actor != "" && actor == strings.ToLower(strings.TrimPrefix(e.Principal, principalUserPrefix))
		case strings.HasPrefix(e.Principal, principalListPrefix):
			if actor != "" {
				if id, err := uuid.Parse(strings.TrimPrefix(e.Principal, principalListPrefix)); err == nil {
					match = lists.member(id, actor)
				}
			}
		}
		if match && e.Permission > perm {
			perm = e.Permission
		}
	}
	return perm
}
