package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func rootOfNodeTx(tx *sql.Tx, space, id uuid.UUID) (uuid.UUID, error) {
	var rootB []byte
	err := tx.QueryRow(`WITH RECURSIVE up(id, parent_id) AS (
		SELECT id, parent_id FROM nodes WHERE id = ? AND space_id = ?
		UNION ALL
		SELECT n.id, n.parent_id FROM nodes n JOIN up u ON n.id = u.parent_id
	) SELECT id FROM up WHERE parent_id IS NULL LIMIT 1`, id[:], space[:]).Scan(&rootB)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.FromBytes(rootB)
}

func loadNodeACLTx(tx *sql.Tx, root uuid.UUID) ([]ACLEntry, error) {
	rows, err := tx.Query(`SELECT node_id, principal, permission, granted_by, granted_at
		FROM node_acl WHERE node_id = ? ORDER BY principal`, root[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ACLEntry{}
	for rows.Next() {
		var idB []byte
		var principal, grantedBy string
		var perm int
		var grantedAt int64
		if err := rows.Scan(&idB, &principal, &perm, &grantedBy, &grantedAt); err != nil {
			return nil, err
		}
		out = append(out, ACLEntry{
			NodeID: root, Principal: principal, Permission: Permission(perm),
			GrantedBy: grantedBy, GrantedAt: time.Unix(0, grantedAt).UTC(),
		})
	}
	return out, rows.Err()
}

func listMemberTx(tx *sql.Tx, listID uuid.UUID, email string) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM user_list_members WHERE list_id = ? AND email = ?`, listID[:], strings.ToLower(strings.TrimSpace(email))).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func evalEntriesTx(tx *sql.Tx, entries []ACLEntry, rootCreator, actor string, admin bool) (Permission, error) {
	if admin || actor == "system" {
		return PermAdmin, nil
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
					ok, err := listMemberTx(tx, id, actor)
					if err != nil {
						return PermNone, err
					}
					match = ok
				}
			}
		}
		if match && e.Permission > perm {
			perm = e.Permission
		}
	}
	return perm, nil
}

func permTx(tx *sql.Tx, root uuid.UUID, actor string, admin bool) (Permission, error) {
	if admin || actor == "system" {
		return PermAdmin, nil
	}
	var createdBy string
	err := tx.QueryRow(`SELECT created_by FROM nodes WHERE id = ? AND parent_id IS NULL`, root[:]).Scan(&createdBy)
	if errors.Is(err, sql.ErrNoRows) {
		return PermNone, ErrNotFound
	}
	if err != nil {
		return PermNone, err
	}
	entries, err := loadNodeACLTx(tx, root)
	if err != nil {
		return PermNone, err
	}
	return evalEntriesTx(tx, entries, createdBy, actor, admin)
}

func requirePermTx(tx *sql.Tx, root uuid.UUID, actor string, admin bool, need Permission) error {
	perm, err := permTx(tx, root, actor, admin)
	if err != nil {
		return err
	}
	if perm < need {
		return fmt.Errorf("%w: %s required", ErrForbidden, need)
	}
	return nil
}

func requireNodePermTx(tx *sql.Tx, space, nodeID uuid.UUID, actor string, admin bool, need Permission) (uuid.UUID, error) {
	root, err := rootOfNodeTx(tx, space, nodeID)
	if err != nil {
		return uuid.Nil, err
	}
	if err := requirePermTx(tx, root, actor, admin, need); err != nil {
		return root, err
	}
	return root, nil
}

func insertACLRowTx(tx *sql.Tx, root uuid.UUID, principal string, perm Permission, grantedBy string, now time.Time) error {
	_, err := tx.Exec(`INSERT INTO node_acl(node_id, principal, permission, granted_by, granted_at) VALUES(?,?,?,?,?)`,
		root[:], principal, perm, grantedBy, now.UnixNano())
	return err
}

func insertDefaultACLTx(tx *sql.Tx, root uuid.UUID, creator string, now time.Time) error {
	if err := insertACLRowTx(tx, root, PrincipalPublic, PermView, creator, now); err != nil {
		return err
	}
	if err := insertACLRowTx(tx, root, PrincipalAuthenticated, PermModify, creator, now); err != nil {
		return err
	}
	if email, err := NormalizeEmail(creator); err == nil {
		if err := insertACLRowTx(tx, root, principalUserPrefix+email, PermAdmin, creator, now); err != nil {
			return err
		}
	}
	return nil
}

func listExistsTx(tx *sql.Tx, id uuid.UUID) (bool, error) {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM user_lists WHERE id = ?`, id[:]).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func opSetACL(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	var parentB []byte
	err := tx.QueryRow(`SELECT parent_id FROM nodes WHERE id = ? AND space_id = ?`, op.NodeID[:], op.Space[:]).Scan(&parentB)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(parentB) > 0 {
		return nil, fmt.Errorf("%w: acl only on root nodes", ErrValidation)
	}
	if err := requirePermTx(tx, op.NodeID, op.Actor, op.ActorAdmin, PermAdmin); err != nil {
		return nil, err
	}
	entries, err := NormalizeACL(op.ACL)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Principal, principalListPrefix) {
			id, err := uuid.Parse(strings.TrimPrefix(e.Principal, principalListPrefix))
			if err != nil {
				return nil, fmt.Errorf("%w: invalid list principal", ErrValidation)
			}
			ok, err := listExistsTx(tx, id)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("%w: list not found", ErrValidation)
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM node_acl WHERE node_id = ?`, op.NodeID[:]); err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := insertACLRowTx(tx, op.NodeID, e.Principal, e.Permission, op.Actor, now); err != nil {
			return nil, err
		}
	}
	op.ACL = entries
	return []Change{{Type: "acl.changed", NodeID: op.NodeID, SpaceID: op.Space}}, nil
}

func loadUserListTx(tx *sql.Tx, id uuid.UUID) (*UserList, error) {
	var idB []byte
	var name, createdBy, updatedBy string
	var createdAt, updatedAt int64
	err := tx.QueryRow(`SELECT id, name, created_at, created_by, updated_at, updated_by FROM user_lists WHERE id = ?`, id[:]).
		Scan(&idB, &name, &createdAt, &createdBy, &updatedAt, &updatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT email FROM user_list_members WHERE list_id = ? ORDER BY email`, id[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []string{}
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}
		members = append(members, email)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	uid, err := uuid.FromBytes(idB)
	if err != nil {
		return nil, err
	}
	return &UserList{
		ID: uid, Name: name, Members: members,
		CreatedAt: time.Unix(0, createdAt).UTC(), CreatedBy: createdBy,
		UpdatedAt: time.Unix(0, updatedAt).UTC(), UpdatedBy: updatedBy,
	}, nil
}

func listNameConflictTx(tx *sql.Tx, name string, except uuid.UUID) (bool, error) {
	var idB []byte
	err := tx.QueryRow(`SELECT id FROM user_lists WHERE name COLLATE NOCASE = ?`, name).Scan(&idB)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if except != uuid.Nil {
		if id, err := uuid.FromBytes(idB); err == nil && id == except {
			return false, nil
		}
	}
	return true, nil
}

func opCreateList(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	actor := strings.ToLower(strings.TrimSpace(op.Actor))
	if _, err := NormalizeEmail(actor); err != nil {
		return nil, err
	}
	name, err := ValidateListName(op.Name)
	if err != nil {
		return nil, err
	}
	members, err := NormalizeListMembers(op.Members)
	if err != nil {
		return nil, err
	}
	conflict, err := listNameConflictTx(tx, name, uuid.Nil)
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, fmt.Errorf("%w: list name exists", ErrConflict)
	}
	id := op.ListID
	if id == uuid.Nil {
		id, err = uuid.NewRandom()
		if err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO user_lists(id, name, created_at, created_by, updated_at, updated_by) VALUES(?,?,?,?,?,?)`,
		id[:], name, now.UnixNano(), actor, now.UnixNano(), actor); err != nil {
		return nil, err
	}
	for _, email := range members {
		if _, err := tx.Exec(`INSERT INTO user_list_members(list_id, email) VALUES(?,?)`, id[:], email); err != nil {
			return nil, err
		}
	}
	loaded, err := loadUserListTx(tx, id)
	if err != nil {
		return nil, err
	}
	op.ResultList = loaded
	return []Change{{Type: "list.changed", NodeID: id}}, nil
}

func listAdminAllowed(createdBy, actor string, admin bool) bool {
	if admin || actor == "system" {
		return true
	}
	email, err := NormalizeEmail(actor)
	if err != nil {
		return false
	}
	return strings.EqualFold(createdBy, email)
}

func opUpdateList(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	if op.ListID == uuid.Nil {
		return nil, ErrNotFound
	}
	existing, err := loadUserListTx(tx, op.ListID)
	if err != nil {
		return nil, err
	}
	if !listAdminAllowed(existing.CreatedBy, op.Actor, op.ActorAdmin) {
		return nil, fmt.Errorf("%w: list owner or admin required", ErrForbidden)
	}
	name, err := ValidateListName(op.Name)
	if err != nil {
		return nil, err
	}
	members, err := NormalizeListMembers(op.Members)
	if err != nil {
		return nil, err
	}
	conflict, err := listNameConflictTx(tx, name, op.ListID)
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, fmt.Errorf("%w: list name exists", ErrConflict)
	}
	actor := strings.ToLower(strings.TrimSpace(op.Actor))
	if _, err := tx.Exec(`UPDATE user_lists SET name = ?, updated_at = ?, updated_by = ? WHERE id = ?`,
		name, now.UnixNano(), actor, op.ListID[:]); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM user_list_members WHERE list_id = ?`, op.ListID[:]); err != nil {
		return nil, err
	}
	for _, email := range members {
		if _, err := tx.Exec(`INSERT INTO user_list_members(list_id, email) VALUES(?,?)`, op.ListID[:], email); err != nil {
			return nil, err
		}
	}
	loaded, err := loadUserListTx(tx, op.ListID)
	if err != nil {
		return nil, err
	}
	op.ResultList = loaded
	return []Change{{Type: "list.changed", NodeID: op.ListID}}, nil
}

func opDeleteList(tx *sql.Tx, op *Op, now time.Time) ([]Change, error) {
	if err := ValidateActor(op.Actor); err != nil {
		return nil, err
	}
	if op.ListID == uuid.Nil {
		return nil, ErrNotFound
	}
	existing, err := loadUserListTx(tx, op.ListID)
	if err != nil {
		return nil, err
	}
	if !listAdminAllowed(existing.CreatedBy, op.Actor, op.ActorAdmin) {
		return nil, fmt.Errorf("%w: list owner or admin required", ErrForbidden)
	}
	principal := principalListPrefix + op.ListID.String()
	rows, err := tx.Query(`SELECT DISTINCT a.node_id, n.space_id FROM node_acl a JOIN nodes n ON n.id = a.node_id WHERE a.principal = ?`, principal)
	if err != nil {
		return nil, err
	}
	type affected struct {
		node  uuid.UUID
		space uuid.UUID
	}
	var affectedRoots []affected
	for rows.Next() {
		var nodeB, spaceB []byte
		if err := rows.Scan(&nodeB, &spaceB); err != nil {
			rows.Close()
			return nil, err
		}
		nid, err := uuid.FromBytes(nodeB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		sid, err := uuid.FromBytes(spaceB)
		if err != nil {
			rows.Close()
			return nil, err
		}
		affectedRoots = append(affectedRoots, affected{node: nid, space: sid})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if _, err := tx.Exec(`DELETE FROM node_acl WHERE principal = ?`, principal); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM user_lists WHERE id = ?`, op.ListID[:]); err != nil {
		return nil, err
	}
	changes := []Change{{Type: "list.changed", NodeID: op.ListID, SpaceID: uuid.Nil}}
	for _, a := range affectedRoots {
		changes = append(changes, Change{Type: "acl.changed", NodeID: a.node, SpaceID: a.space})
	}
	return changes, nil
}
