/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package postgresql

// Agent Boards store (migration 0035). Ciphertext, wrapped keys and signatures
// are opaque here: the operator verifies envelopes with internal/boardcrypto
// before storing them and never decrypts. Tenant tables run under the call's
// RLS scope (WithTenant / WithPlatform); board_ca_keys has no tenant and is
// platform-only.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// isUniqueViolation reports a PostgreSQL unique_violation (SQLSTATE 23505).
func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Errors returned by the board store.
var (
	ErrBoardNotFound   = errors.New("postgres: board not found")
	ErrBoardClosed     = errors.New("postgres: board is closed")
	ErrBoardConflict   = errors.New("postgres: board row already exists")
	ErrPlatformOnly    = errors.New("postgres: operation requires the platform scope")
	ErrNotBoardMember  = errors.New("postgres: agent is not a board member")
	ErrBoardNoTenantID = errors.New("postgres: board row needs a tenant ID")
)

// Board statuses, kinds and wake statuses (match the migration CHECKs).
const (
	BoardOpen   = "open"
	BoardPaused = "paused"
	BoardClosed = "closed"

	WakePending   = "pending"
	WakeRunning   = "running"
	WakeSucceeded = "succeeded"
	WakeFailed    = "failed"
	WakeCoalesced = "coalesced"
	WakeBlocked   = "blocked"
)

const activeCond = `active`

// BoardKeyRow is a sealed key row shared by tenant_audit_keys and agent_kem_keys.
type BoardKeyRow struct {
	TenantID         string
	Namespace        string // agent keys only
	AgentName        string // agent keys only
	Version          int32
	KEMID            uint16
	PublicKey        []byte
	CertBytes        []byte
	SealedPrivateKey []byte
	KEKID            string
	Active           bool
	CreatedAt        time.Time
}

// BoardCAKeyRow is a cluster Board CA key row.
type BoardCAKeyRow struct {
	ID               string
	PublicKey        []byte
	SealedPrivateKey []byte
	KEKID            string
	Active           bool
	CreatedAt        time.Time
}

// Board is one collaboration room.
type Board struct {
	ID                string
	TenantID          string
	Namespace         string
	Name              string
	Topic             string
	Kind              string
	RootRunID         string
	WorkflowName      string
	CreatedByType     string
	CreatedByID       string
	Status            string
	MaxWakes          int32
	WakeCount         int32
	BudgetMaxUSD      float64
	SpentUSD          float64
	IdleSandboxTTLSec int32
	NextSeq           int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ClosedAt          *time.Time
}

// BoardMember is a participant plus its per-(board, agent) runtime state.
type BoardMember struct {
	BoardID              string
	TenantID             string
	Namespace            string
	AgentName            string
	Role                 string
	AddedBy              string
	SandboxName          string
	LastRunID            string
	LastHarnessSessionID string
	LastReadSeq          int64
	ActiveWakeRunID      string
	JoinedAt             time.Time
}

// BoardWrappedKey is one recipient's wrapped DEK on a message or artifact.
type BoardWrappedKey struct {
	RecipientID string
	KEMID       uint16
	KeyVersion  int32
	WrappedDEK  []byte
}

// BoardMessage is a stored signed+encrypted message.
type BoardMessage struct {
	BoardID         string
	Seq             int64
	MsgID           string
	TenantID        string
	SenderType      string
	SenderID        string
	SenderRunID     string
	RecipientsHash  string
	IsNarrowed      bool
	CanonicalHeader []byte
	Ciphertext      []byte
	Signature       []byte
	SenderCert      []byte
	CreatedAt       time.Time
}

// BoardArtifact is a stored signed+encrypted artifact version.
type BoardArtifact struct {
	BoardID         string
	Name            string
	Version         int32
	TenantID        string
	MsgID           string
	ContentType     string
	SizeBytes       int64
	PlaintextSHA384 string
	IsNarrowed      bool
	CanonicalHeader []byte
	Ciphertext      []byte
	Signature       []byte
	SenderCert      []byte
	CreatedAt       time.Time
}

// ReadableMessage is a message with the requesting recipient's wrapped key.
type ReadableMessage struct {
	BoardMessage
	Key BoardWrappedKey
}

// ReadableArtifact is an artifact version with the requesting recipient's key.
type ReadableArtifact struct {
	BoardArtifact
	Key BoardWrappedKey
}

// BoardWake is a wake-on-message audit row.
type BoardWake struct {
	ID           string
	TenantID     string
	BoardID      string
	Namespace    string
	AgentName    string
	TriggerMsgID string
	RunID        string
	Status       string
	Reason       string
	CreatedAt    time.Time
	CompletedAt  *time.Time
}

func (s *Store) needPlatform(ctx context.Context) error {
	scope, err := s.scopeOf(ctx)
	if err != nil {
		return err
	}
	if scope != PlatformScope {
		return ErrPlatformOnly
	}
	return nil
}

// ---- Board CA keys (platform-scoped) ----

// InsertBoardCAKey stores a CA key. When Active, every other CA key is
// deactivated in the same transaction (one active CA at a time).
func (s *Store) InsertBoardCAKey(ctx context.Context, k BoardCAKeyRow) error {
	if err := s.needPlatform(ctx); err != nil {
		return err
	}
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		if k.Active {
			if _, err := tx.ExecContext(ctx, `UPDATE board_ca_keys SET active = false WHERE active`); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO board_ca_keys (id, algorithm, public_key, sealed_private_key, kek_id, active)
			VALUES ($1, 'ml-dsa-87', $2, $3, $4, $5)`,
			k.ID, k.PublicKey, k.SealedPrivateKey, k.KEKID, k.Active)
		return err
	})
}

// InsertBoardCAKeyIfNone stores k as the active CA only when no CA is active
// yet, so concurrent operator replicas converge on one CA. It reports whether
// this call inserted.
func (s *Store) InsertBoardCAKeyIfNone(ctx context.Context, k BoardCAKeyRow) (bool, error) {
	if err := s.needPlatform(ctx); err != nil {
		return false, err
	}
	inserted := false
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('board-ca-bootstrap'))`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM board_ca_keys WHERE active)`).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO board_ca_keys (id, algorithm, public_key, sealed_private_key, kek_id, active)
			VALUES ($1, 'ml-dsa-87', $2, $3, $4, true)`, k.ID, k.PublicKey, k.SealedPrivateKey, k.KEKID)
		inserted = err == nil
		return err
	})
	return inserted, err
}

// GetBoardCAKey returns the CA key with the given ID, or the active one when id is "".
func (s *Store) GetBoardCAKey(ctx context.Context, id string) (*BoardCAKeyRow, error) {
	if err := s.needPlatform(ctx); err != nil {
		return nil, err
	}
	var out BoardCAKeyRow
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		q := `SELECT id, public_key, sealed_private_key, kek_id, active, created_at FROM board_ca_keys WHERE `
		var args []any
		if id == "" {
			q += activeCond
		} else {
			q += `id = $1`
			args = append(args, id)
		}
		return tx.QueryRowContext(ctx, q, args...).Scan(&out.ID, &out.PublicKey, &out.SealedPrivateKey, &out.KEKID, &out.Active, &out.CreatedAt)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBoardNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- Tenant audit keys ----

// InsertTenantAuditKey stores a tenant audit key at k.Version (> 0) and makes it
// the active one; earlier versions stay for historical decryption. The version
// is chosen by the caller because it is bound into the sealing AAD. A taken
// version returns ErrBoardConflict so the caller can reload and retry.
func (s *Store) InsertTenantAuditKey(ctx context.Context, k BoardKeyRow) error {
	if k.Version <= 0 {
		return errors.New("postgres: audit key version must be positive")
	}
	return s.scoped(ctx, func(tx dbtx, scope string) error {
		tenant, err := rowTenant(scope, k.TenantID)
		if err != nil {
			return err
		}
		if tenant == "" {
			return ErrBoardNoTenantID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_audit_keys SET active = false WHERE tenant_id = $1 AND active`, tenant); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO tenant_audit_keys (tenant_id, version, kem_id, public_key, cert_bytes, sealed_private_key, kek_id, active)
			VALUES ($1, $2, $3, $4, $5, $6, $7, true)`,
			tenant, k.Version, int(k.KEMID), k.PublicKey, k.CertBytes, k.SealedPrivateKey, k.KEKID)
		if isUniqueViolation(err) {
			return ErrBoardConflict
		}
		return err
	})
}

// GetTenantAuditKey returns a tenant's audit key: the active one when version
// is 0, else that exact version.
func (s *Store) GetTenantAuditKey(ctx context.Context, tenantID string, version int32) (*BoardKeyRow, error) {
	var out BoardKeyRow
	err := s.scoped(ctx, func(tx dbtx, scope string) error {
		tenant, ok := tenantArg(scope, tenantID)
		if !ok {
			return ErrBoardNoTenantID
		}
		q := `SELECT tenant_id, version, kem_id, public_key, cert_bytes, sealed_private_key, kek_id, active, created_at
			FROM tenant_audit_keys WHERE tenant_id = $1 AND `
		args := []any{tenant}
		if version == 0 {
			q += activeCond
		} else {
			q += `version = $2`
			args = append(args, version)
		}
		var kem int
		err := tx.QueryRowContext(ctx, q, args...).Scan(&out.TenantID, &out.Version, &kem, &out.PublicKey, &out.CertBytes, &out.SealedPrivateKey, &out.KEKID, &out.Active, &out.CreatedAt)
		out.KEMID = uint16(kem)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBoardNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- Agent KEM keys ----

// InsertAgentKEMKey stores an agent KEM key at k.Version (> 0) and makes it
// active. See InsertTenantAuditKey for the version contract.
func (s *Store) InsertAgentKEMKey(ctx context.Context, k BoardKeyRow) error {
	if k.Version <= 0 {
		return errors.New("postgres: agent key version must be positive")
	}
	return s.scoped(ctx, func(tx dbtx, scope string) error {
		tenant, err := rowTenant(scope, k.TenantID)
		if err != nil {
			return err
		}
		if tenant == "" {
			return ErrBoardNoTenantID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_kem_keys SET active = false WHERE tenant_id = $1 AND namespace = $2 AND agent_name = $3 AND active`,
			tenant, k.Namespace, k.AgentName); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO agent_kem_keys (tenant_id, namespace, agent_name, version, kem_id, public_key, cert_bytes, sealed_private_key, kek_id, active)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, true)`,
			tenant, k.Namespace, k.AgentName, k.Version, int(k.KEMID), k.PublicKey, k.CertBytes, k.SealedPrivateKey, k.KEKID)
		if isUniqueViolation(err) {
			return ErrBoardConflict
		}
		return err
	})
}

// GetAgentKEMKey returns an agent's KEM key: the active one when version is 0.
func (s *Store) GetAgentKEMKey(ctx context.Context, tenantID, namespace, agent string, version int32) (*BoardKeyRow, error) {
	var out BoardKeyRow
	err := s.scoped(ctx, func(tx dbtx, scope string) error {
		tenant, ok := tenantArg(scope, tenantID)
		if !ok {
			return ErrBoardNoTenantID
		}
		q := `SELECT tenant_id, namespace, agent_name, version, kem_id, public_key, cert_bytes, sealed_private_key, kek_id, active, created_at
			FROM agent_kem_keys WHERE tenant_id = $1 AND namespace = $2 AND agent_name = $3 AND `
		args := []any{tenant, namespace, agent}
		if version == 0 {
			q += activeCond
		} else {
			q += `version = $4`
			args = append(args, version)
		}
		var kem int
		err := tx.QueryRowContext(ctx, q, args...).Scan(&out.TenantID, &out.Namespace, &out.AgentName, &out.Version, &kem, &out.PublicKey, &out.CertBytes, &out.SealedPrivateKey, &out.KEKID, &out.Active, &out.CreatedAt)
		out.KEMID = uint16(kem)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBoardNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- Boards and members ----

const boardCols = `id, tenant_id, namespace, name, topic, kind, root_run_id, workflow_name, created_by_type, created_by_id,
	status, max_wakes, wake_count, budget_max_usd, spent_usd, idle_sandbox_ttl_sec, next_seq, created_at, updated_at, closed_at`

func scanBoard(r interface{ Scan(...any) error }) (*Board, error) {
	var b Board
	var closed sql.NullTime
	if err := r.Scan(&b.ID, &b.TenantID, &b.Namespace, &b.Name, &b.Topic, &b.Kind, &b.RootRunID, &b.WorkflowName,
		&b.CreatedByType, &b.CreatedByID, &b.Status, &b.MaxWakes, &b.WakeCount, &b.BudgetMaxUSD, &b.SpentUSD,
		&b.IdleSandboxTTLSec, &b.NextSeq, &b.CreatedAt, &b.UpdatedAt, &closed); err != nil {
		return nil, err
	}
	if closed.Valid {
		t := closed.Time
		b.ClosedAt = &t
	}
	return &b, nil
}

// CreateBoard inserts a board and its initial members in one transaction. A
// zero Status defaults to open; a duplicate standing-board name returns
// ErrBoardConflict.
func (s *Store) CreateBoard(ctx context.Context, b Board, members []BoardMember) (*Board, error) {
	var out *Board
	err := s.scoped(ctx, func(tx dbtx, scope string) error {
		tenant, err := rowTenant(scope, b.TenantID)
		if err != nil {
			return err
		}
		if tenant == "" {
			return ErrBoardNoTenantID
		}
		if b.Status == "" {
			b.Status = BoardOpen
		}
		if b.MaxWakes == 0 {
			b.MaxWakes = 1000000
		}
		if b.IdleSandboxTTLSec == 0 {
			b.IdleSandboxTTLSec = 900
		}
		row := tx.QueryRowContext(ctx, `
			INSERT INTO boards (id, tenant_id, namespace, name, topic, kind, root_run_id, workflow_name,
				created_by_type, created_by_id, status, max_wakes, budget_max_usd, idle_sandbox_ttl_sec)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			RETURNING `+boardCols,
			b.ID, tenant, b.Namespace, b.Name, b.Topic, b.Kind, b.RootRunID, b.WorkflowName,
			b.CreatedByType, b.CreatedByID, b.Status, b.MaxWakes, b.BudgetMaxUSD, b.IdleSandboxTTLSec)
		out, err = scanBoard(row)
		if err != nil {
			if isUniqueViolation(err) {
				return ErrBoardConflict
			}
			return err
		}
		for _, m := range members {
			if err := insertMember(ctx, tx, tenant, b.ID, m); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func insertMember(ctx context.Context, tx dbtx, tenant, boardID string, m BoardMember) error {
	role := m.Role
	if role == "" {
		role = "read_write"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO board_members (board_id, tenant_id, namespace, agent_name, role, added_by)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (board_id, namespace, agent_name) DO NOTHING`,
		boardID, tenant, m.Namespace, m.AgentName, role, m.AddedBy)
	return err
}

// AddBoardMember adds a member to an open or paused board (idempotent).
func (s *Store) AddBoardMember(ctx context.Context, boardID string, m BoardMember) error {
	return s.scoped(ctx, func(tx dbtx, scope string) error {
		b, err := scanBoard(tx.QueryRowContext(ctx, `SELECT `+boardCols+` FROM boards WHERE id = $1 FOR SHARE`, boardID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBoardNotFound
		}
		if err != nil {
			return err
		}
		if b.Status == BoardClosed {
			return ErrBoardClosed
		}
		return insertMember(ctx, tx, b.TenantID, boardID, m)
	})
}

// GetBoard returns a board visible to the call's scope.
func (s *Store) GetBoard(ctx context.Context, boardID string) (*Board, error) {
	var out *Board
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		var err error
		out, err = scanBoard(tx.QueryRowContext(ctx, `SELECT `+boardCols+` FROM boards WHERE id = $1`, boardID))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBoardNotFound
	}
	return out, err
}

// BoardFilter narrows ListBoards. TenantID is only honored under the platform scope.
type BoardFilter struct {
	TenantID     string
	Namespace    string
	Namespaces   []string
	Status       string
	RootRunID    string
	WorkflowName string
	Limit        int
}

// ListBoards lists boards, newest activity first.
func (s *Store) ListBoards(ctx context.Context, f BoardFilter) ([]Board, error) {
	var out []Board
	err := s.scoped(ctx, func(tx dbtx, scope string) error {
		q := `SELECT ` + boardCols + ` FROM boards WHERE true`
		var args []any
		add := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
		if cond, ok := tenantFilter(scope, f.TenantID, add); ok {
			q += " AND " + cond
		}
		if len(f.Namespaces) > 0 {
			ph := make([]string, len(f.Namespaces))
			for i, ns := range f.Namespaces {
				ph[i] = add(ns)
			}
			q += " AND namespace IN (" + strings.Join(ph, ", ") + ")"
		}
		if f.Namespace != "" {
			q += " AND namespace = " + add(f.Namespace)
		}
		if f.Status != "" {
			q += " AND status = " + add(f.Status)
		}
		if f.RootRunID != "" {
			q += " AND root_run_id = " + add(f.RootRunID)
		}
		if f.WorkflowName != "" {
			q += " AND workflow_name = " + add(f.WorkflowName)
		}
		limit := f.Limit
		if limit <= 0 || limit > 500 {
			limit = 100
		}
		q += " ORDER BY updated_at DESC LIMIT " + add(limit)
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			b, err := scanBoard(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

// SetBoardStatus moves a board between open and paused, or to closed. A closed
// board never reopens.
func (s *Store) SetBoardStatus(ctx context.Context, boardID, status string) error {
	if status != BoardOpen && status != BoardPaused && status != BoardClosed {
		return fmt.Errorf("postgres: invalid board status %q", status)
	}
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE boards SET status = $2, updated_at = now(),
				closed_at = CASE WHEN $2 = 'closed' THEN now() ELSE closed_at END
			WHERE id = $1 AND status <> 'closed'`, boardID, status)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrBoardNotFound
		}
		return nil
	})
}

// AddBoardSpend adds a per-run spend delta (never a cumulative total) to the board.
func (s *Store) AddBoardSpend(ctx context.Context, boardID string, deltaUSD float64) error {
	if deltaUSD < 0 {
		return errors.New("postgres: board spend delta must be non-negative")
	}
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		_, err := tx.ExecContext(ctx, `UPDATE boards SET spent_usd = spent_usd + $2, updated_at = now() WHERE id = $1`, boardID, deltaUSD)
		return err
	})
}

const memberCols = `board_id, tenant_id, namespace, agent_name, role, added_by, sandbox_name, last_run_id,
	last_harness_session_id, last_read_seq, active_wake_run_id, joined_at`

// ListBoardMembers returns a board's members.
func (s *Store) ListBoardMembers(ctx context.Context, boardID string) ([]BoardMember, error) {
	var out []BoardMember
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+memberCols+` FROM board_members WHERE board_id = $1 ORDER BY namespace, agent_name`, boardID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var m BoardMember
			if err := rows.Scan(&m.BoardID, &m.TenantID, &m.Namespace, &m.AgentName, &m.Role, &m.AddedBy, &m.SandboxName,
				&m.LastRunID, &m.LastHarnessSessionID, &m.LastReadSeq, &m.ActiveWakeRunID, &m.JoinedAt); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// UpdateMemberState records continuity state after a wake turn. Empty strings
// leave the stored value unchanged; lastReadSeq only moves forward.
func (s *Store) UpdateMemberState(ctx context.Context, boardID, namespace, agent, sandboxName, lastRunID, harnessSession string, lastReadSeq int64) error {
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE board_members SET
				sandbox_name = COALESCE(NULLIF($4, ''), sandbox_name),
				last_run_id = COALESCE(NULLIF($5, ''), last_run_id),
				last_harness_session_id = COALESCE(NULLIF($6, ''), last_harness_session_id),
				last_read_seq = GREATEST(last_read_seq, $7)
			WHERE board_id = $1 AND namespace = $2 AND agent_name = $3`,
			boardID, namespace, agent, sandboxName, lastRunID, harnessSession, lastReadSeq)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotBoardMember
		}
		return nil
	})
}

// ---- Messages ----

// AppendBoardMessage atomically assigns the next board sequence number and
// stores the message with its wrapped keys. The board must not be closed.
// The caller has already verified the envelope (boardcrypto.VerifyForWrite).
func (s *Store) AppendBoardMessage(ctx context.Context, boardID string, m BoardMessage, keys []BoardWrappedKey) (int64, error) {
	var seq int64
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		var tenant, status string
		if err := tx.QueryRowContext(ctx, `
			UPDATE boards SET next_seq = next_seq + 1, updated_at = now()
			WHERE id = $1 AND status <> 'closed'
			RETURNING tenant_id, status, next_seq - 1`, boardID).Scan(&tenant, &status, &seq); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return s.boardMissingOrClosed(ctx, tx, boardID)
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO board_messages (board_id, seq, msg_id, tenant_id, sender_type, sender_id, sender_run_id,
				recipients_hash, is_narrowed, canonical_header, ciphertext, signature, sender_cert)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			boardID, seq, m.MsgID, tenant, m.SenderType, m.SenderID, m.SenderRunID, m.RecipientsHash, m.IsNarrowed,
			m.CanonicalHeader, m.Ciphertext, m.Signature, m.SenderCert); err != nil {
			if isUniqueViolation(err) {
				return ErrBoardConflict
			}
			return err
		}
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO board_message_keys (board_id, msg_id, tenant_id, recipient_id, kem_id, key_version, wrapped_dek)
				VALUES ($1,$2,$3,$4,$5,$6,$7)`,
				boardID, m.MsgID, tenant, k.RecipientID, int(k.KEMID), k.KeyVersion, k.WrappedDEK); err != nil {
				return err
			}
		}
		return nil
	})
	return seq, err
}

func (s *Store) boardMissingOrClosed(ctx context.Context, tx dbtx, boardID string) error {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM boards WHERE id = $1`, boardID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBoardNotFound
	}
	if err != nil {
		return err
	}
	return ErrBoardClosed
}

// ListReadableMessages returns messages with seq > sinceSeq for which
// recipientID holds a wrapped key. Messages the recipient was excluded from
// are not returned (cryptographic visibility enforced in SQL).
func (s *Store) ListReadableMessages(ctx context.Context, boardID, recipientID string, sinceSeq int64, limit int) ([]ReadableMessage, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []ReadableMessage
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT m.board_id, m.seq, m.msg_id, m.tenant_id, m.sender_type, m.sender_id, m.sender_run_id, m.recipients_hash,
			       m.is_narrowed, m.canonical_header, m.ciphertext, m.signature, m.sender_cert, m.created_at,
			       k.recipient_id, k.kem_id, k.key_version, k.wrapped_dek
			FROM board_messages m
			JOIN board_message_keys k ON k.board_id = m.board_id AND k.msg_id = m.msg_id
			WHERE m.board_id = $1 AND k.recipient_id = $2 AND m.seq > $3
			ORDER BY m.seq LIMIT $4`, boardID, recipientID, sinceSeq, limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var r ReadableMessage
			var kem int
			if err := rows.Scan(&r.BoardID, &r.Seq, &r.MsgID, &r.TenantID, &r.SenderType, &r.SenderID, &r.SenderRunID, &r.RecipientsHash,
				&r.IsNarrowed, &r.CanonicalHeader, &r.Ciphertext, &r.Signature, &r.SenderCert, &r.CreatedAt,
				&r.Key.RecipientID, &kem, &r.Key.KeyVersion, &r.Key.WrappedDEK); err != nil {
				return err
			}
			r.Key.KEMID = uint16(kem)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// MaxBoardSeq returns the highest assigned sequence number on the board (0 if none).
func (s *Store) MaxBoardSeq(ctx context.Context, boardID string) (int64, error) {
	var n int64
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		err := tx.QueryRowContext(ctx, `SELECT next_seq - 1 FROM boards WHERE id = $1`, boardID).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBoardNotFound
		}
		return err
	})
	return n, err
}

// AddMessageKeys stores additional wrapped keys for an existing message
// (board_invite re-wraps). Existing rows are left untouched.
func (s *Store) AddMessageKeys(ctx context.Context, boardID, msgID string, keys []BoardWrappedKey) error {
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		for _, k := range keys {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO board_message_keys (board_id, msg_id, tenant_id, recipient_id, kem_id, key_version, wrapped_dek)
				SELECT board_id, msg_id, tenant_id, $3, $4, $5, $6 FROM board_messages WHERE board_id = $1 AND msg_id = $2
				ON CONFLICT DO NOTHING`, boardID, msgID, k.RecipientID, int(k.KEMID), k.KeyVersion, k.WrappedDEK)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				var exists bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM board_message_keys WHERE board_id=$1 AND msg_id=$2 AND recipient_id=$3)`,
					boardID, msgID, k.RecipientID).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return ErrBoardNotFound
				}
			}
		}
		return nil
	})
}

// ---- Artifacts ----

// NextArtifactVersion returns the version the next PutBoardArtifact must use.
// The version is part of the signed header, so callers fetch it before sealing.
func (s *Store) NextArtifactVersion(ctx context.Context, boardID, name string) (int32, error) {
	var v int32
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		return tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM board_artifacts WHERE board_id = $1 AND name = $2`, boardID, name).Scan(&v)
	})
	return v, err
}

// PutBoardArtifact stores one artifact version with its wrapped keys. A version
// that already exists returns ErrBoardConflict (artifacts are immutable).
func (s *Store) PutBoardArtifact(ctx context.Context, a BoardArtifact, keys []BoardWrappedKey) error {
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		var tenant, status string
		if err := tx.QueryRowContext(ctx, `SELECT tenant_id, status FROM boards WHERE id = $1 FOR SHARE`, a.BoardID).Scan(&tenant, &status); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBoardNotFound
			}
			return err
		}
		if status == BoardClosed {
			return ErrBoardClosed
		}
		ct := a.ContentType
		if ct == "" {
			ct = "text/plain"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO board_artifacts (board_id, name, version, tenant_id, msg_id, content_type, size_bytes, plaintext_sha384,
				is_narrowed, canonical_header, ciphertext, signature, sender_cert)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			a.BoardID, a.Name, a.Version, tenant, a.MsgID, ct, a.SizeBytes, a.PlaintextSHA384, a.IsNarrowed,
			a.CanonicalHeader, a.Ciphertext, a.Signature, a.SenderCert); err != nil {
			if isUniqueViolation(err) {
				return ErrBoardConflict
			}
			return err
		}
		for _, k := range keys {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO board_artifact_keys (board_id, name, version, tenant_id, recipient_id, kem_id, key_version, wrapped_dek)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
				a.BoardID, a.Name, a.Version, tenant, k.RecipientID, int(k.KEMID), k.KeyVersion, k.WrappedDEK); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetReadableArtifact returns an artifact version for which recipientID holds
// a wrapped key; version 0 selects the latest readable version.
func (s *Store) GetReadableArtifact(ctx context.Context, boardID, name string, version int32, recipientID string) (*ReadableArtifact, error) {
	var out ReadableArtifact
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		var kem int
		err := tx.QueryRowContext(ctx, `
			SELECT a.board_id, a.name, a.version, a.tenant_id, a.msg_id, a.content_type, a.size_bytes, a.plaintext_sha384,
			       a.is_narrowed, a.canonical_header, a.ciphertext, a.signature, a.sender_cert, a.created_at,
			       k.recipient_id, k.kem_id, k.key_version, k.wrapped_dek
			FROM board_artifacts a
			JOIN board_artifact_keys k ON k.board_id = a.board_id AND k.name = a.name AND k.version = a.version
			WHERE a.board_id = $1 AND a.name = $2 AND k.recipient_id = $3 AND ($4 = 0 OR a.version = $4)
			ORDER BY a.version DESC LIMIT 1`, boardID, name, recipientID, version).Scan(
			&out.BoardID, &out.Name, &out.Version, &out.TenantID, &out.MsgID, &out.ContentType, &out.SizeBytes, &out.PlaintextSHA384,
			&out.IsNarrowed, &out.CanonicalHeader, &out.Ciphertext, &out.Signature, &out.SenderCert, &out.CreatedAt,
			&out.Key.RecipientID, &kem, &out.Key.KeyVersion, &out.Key.WrappedDEK)
		out.Key.KEMID = uint16(kem)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBoardNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- Wakes ----

// WakeRequest asks for a wake of one member for one trigger message.
type WakeRequest struct {
	WakeID       string
	BoardID      string
	Namespace    string
	AgentName    string
	TriggerMsgID string
}

// ReserveWake is the atomic wake gate (spec §8.2). Under a row lock on the
// board it checks status, membership, the wake ceiling and the budget, then
// applies single-flight coalescing. It records a board_wakes row whose status
// is pending (caller must dispatch), coalesced or blocked, and returns it.
// Policy checks (bilateral policy, allowWake) happen before calling.
func (s *Store) ReserveWake(ctx context.Context, r WakeRequest) (*BoardWake, error) {
	var out BoardWake
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		b, err := scanBoard(tx.QueryRowContext(ctx, `SELECT `+boardCols+` FROM boards WHERE id = $1 FOR UPDATE`, r.BoardID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBoardNotFound
		}
		if err != nil {
			return err
		}
		var active string
		err = tx.QueryRowContext(ctx, `SELECT active_wake_run_id FROM board_members WHERE board_id = $1 AND namespace = $2 AND agent_name = $3 FOR UPDATE`,
			r.BoardID, r.Namespace, r.AgentName).Scan(&active)
		status, reason := WakePending, ""
		switch {
		case errors.Is(err, sql.ErrNoRows):
			status, reason = WakeBlocked, "not a board member"
		case err != nil:
			return err
		case b.Status != BoardOpen:
			status, reason = WakeBlocked, "board is "+b.Status
		case b.WakeCount >= b.MaxWakes:
			status, reason = WakeBlocked, "maxWakesPerBoard reached"
		case b.BudgetMaxUSD > 0 && b.SpentUSD >= b.BudgetMaxUSD:
			status, reason = WakeBlocked, "board budget exhausted"
		case active != "":
			status, reason = WakeCoalesced, "wake already in flight"
		}
		if status == WakePending {
			if _, err := tx.ExecContext(ctx, `UPDATE boards SET wake_count = wake_count + 1, updated_at = now() WHERE id = $1`, r.BoardID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE board_members SET active_wake_run_id = $4 WHERE board_id = $1 AND namespace = $2 AND agent_name = $3`,
				r.BoardID, r.Namespace, r.AgentName, "wake:"+r.WakeID); err != nil {
				return err
			}
		}
		var completed sql.NullTime
		err = tx.QueryRowContext(ctx, `
			INSERT INTO board_wakes (id, tenant_id, board_id, namespace, agent_name, trigger_msg_id, status, reason, completed_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8, CASE WHEN $7 = 'pending' THEN NULL ELSE now() END)
			RETURNING id, tenant_id, board_id, namespace, agent_name, trigger_msg_id, run_id, status, reason, created_at, completed_at`,
			r.WakeID, b.TenantID, r.BoardID, r.Namespace, r.AgentName, r.TriggerMsgID, status, reason).Scan(
			&out.ID, &out.TenantID, &out.BoardID, &out.Namespace, &out.AgentName, &out.TriggerMsgID, &out.RunID, &out.Status, &out.Reason, &out.CreatedAt, &completed)
		if completed.Valid {
			t := completed.Time
			out.CompletedAt = &t
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// AttachWakeRun records the run that serves a pending wake and marks it running.
func (s *Store) AttachWakeRun(ctx context.Context, wakeID, runID string) error {
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		var boardID, ns, agent string
		if err := tx.QueryRowContext(ctx, `
			UPDATE board_wakes SET run_id = $2, status = 'running' WHERE id = $1 AND status = 'pending'
			RETURNING board_id, namespace, agent_name`, wakeID, runID).Scan(&boardID, &ns, &agent); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBoardNotFound
			}
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE board_members SET active_wake_run_id = $4, last_run_id = $4 WHERE board_id = $1 AND namespace = $2 AND agent_name = $3`,
			boardID, ns, agent, runID)
		return err
	})
}

// CompleteWake finishes a wake (succeeded or failed) and releases the member's
// single-flight slot.
func (s *Store) CompleteWake(ctx context.Context, wakeID, status, reason string) error {
	if status != WakeSucceeded && status != WakeFailed {
		return fmt.Errorf("postgres: invalid terminal wake status %q", status)
	}
	return s.scoped(ctx, func(tx dbtx, _ string) error {
		var boardID, ns, agent string
		if err := tx.QueryRowContext(ctx, `
			UPDATE board_wakes SET status = $2, reason = $3, completed_at = now()
			WHERE id = $1 AND status IN ('pending','running')
			RETURNING board_id, namespace, agent_name`, wakeID, status, reason).Scan(&boardID, &ns, &agent); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBoardNotFound
			}
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE board_members SET active_wake_run_id = '' WHERE board_id = $1 AND namespace = $2 AND agent_name = $3`,
			boardID, ns, agent)
		return err
	})
}

// MissedWake is a message that was coalesced into a wake whose run ended
// without reading it.
type MissedWake struct {
	Seq        int64
	MsgID      string
	SenderType string
	SenderID   string
}

// MissedWake returns the newest message coalesced into wake wakeID that the
// woken member has still not read, or nil.
func (s *Store) MissedWake(ctx context.Context, wakeID string) (*MissedWake, error) {
	var out *MissedWake
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		var m MissedWake
		err := tx.QueryRowContext(ctx, `
			SELECT msg.seq, msg.msg_id, msg.sender_type, msg.sender_id
			FROM board_wakes done
			JOIN board_wakes w ON w.board_id = done.board_id AND w.namespace = done.namespace
				AND w.agent_name = done.agent_name AND w.status = 'coalesced' AND w.created_at >= done.created_at
			JOIN board_messages msg ON msg.board_id = w.board_id AND msg.msg_id = w.trigger_msg_id
			JOIN board_members mm ON mm.board_id = w.board_id AND mm.namespace = w.namespace AND mm.agent_name = w.agent_name
			WHERE done.id = $1 AND msg.seq > mm.last_read_seq
			ORDER BY msg.seq DESC LIMIT 1`, wakeID).Scan(&m.Seq, &m.MsgID, &m.SenderType, &m.SenderID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil {
			out = &m
		}
		return err
	})
	return out, err
}

// ListBoardWakes returns recent wakes for a board, newest first.
func (s *Store) ListBoardWakes(ctx context.Context, boardID string, limit int) ([]BoardWake, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []BoardWake
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, tenant_id, board_id, namespace, agent_name, trigger_msg_id, run_id, status, reason, created_at, completed_at
			FROM board_wakes WHERE board_id = $1 ORDER BY created_at DESC LIMIT $2`, boardID, limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var w BoardWake
			var c sql.NullTime
			if err := rows.Scan(&w.ID, &w.TenantID, &w.BoardID, &w.Namespace, &w.AgentName, &w.TriggerMsgID, &w.RunID, &w.Status, &w.Reason, &w.CreatedAt, &c); err != nil {
				return err
			}
			if c.Valid {
				t := c.Time
				w.CompletedAt = &t
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out, err
}

// ListActiveBoardWakes returns a board's pending and running wakes, newest
// first, however many newer wake rows there are.
func (s *Store) ListActiveBoardWakes(ctx context.Context, boardID string) ([]BoardWake, error) {
	var out []BoardWake
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, tenant_id, board_id, namespace, agent_name, trigger_msg_id, run_id, status, reason, created_at
			FROM board_wakes WHERE board_id = $1 AND status IN ('pending', 'running')
			ORDER BY created_at DESC LIMIT 500`, boardID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var w BoardWake
			if err := rows.Scan(&w.ID, &w.TenantID, &w.BoardID, &w.Namespace, &w.AgentName, &w.TriggerMsgID, &w.RunID, &w.Status, &w.Reason, &w.CreatedAt); err != nil {
				return err
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out, err
}

// ListBoardsForMember lists boards the agent is a member of, newest activity first.
func (s *Store) ListBoardsForMember(ctx context.Context, namespace, agent string, f BoardFilter) ([]Board, error) {
	var out []Board
	err := s.scoped(ctx, func(tx dbtx, scope string) error {
		q := `SELECT ` + boardCols + ` FROM boards b WHERE EXISTS (
			SELECT 1 FROM board_members m WHERE m.board_id = b.id AND m.namespace = $1 AND m.agent_name = $2)`
		args := []any{namespace, agent}
		add := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
		if cond, ok := tenantFilter(scope, f.TenantID, add); ok {
			q += " AND b." + cond
		}
		if f.Status != "" {
			q += " AND b.status = " + add(f.Status)
		}
		limit := f.Limit
		if limit <= 0 || limit > 500 {
			limit = 100
		}
		q += " ORDER BY b.updated_at DESC LIMIT " + add(limit)
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			b, err := scanBoard(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

// MessageKeys returns every stored wrapped key of the given messages, keyed by
// msg ID. A reader needs the whole set: the sender's signature covers it.
func (s *Store) MessageKeys(ctx context.Context, boardID string, msgIDs []string) (map[string][]BoardWrappedKey, error) {
	out := map[string][]BoardWrappedKey{}
	if len(msgIDs) == 0 {
		return out, nil
	}
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT msg_id, recipient_id, kem_id, key_version, wrapped_dek
			FROM board_message_keys WHERE board_id = $1 AND msg_id = ANY($2) ORDER BY msg_id, recipient_id`,
			boardID, pgTextArray(msgIDs))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			var k BoardWrappedKey
			var kem int
			if err := rows.Scan(&id, &k.RecipientID, &kem, &k.KeyVersion, &k.WrappedDEK); err != nil {
				return err
			}
			k.KEMID = uint16(kem)
			out[id] = append(out[id], k)
		}
		return rows.Err()
	})
	return out, err
}

// ArtifactMeta is an artifact version without its ciphertext.
type ArtifactMeta struct {
	Name            string
	Version         int32
	ContentType     string
	SizeBytes       int64
	PlaintextSHA384 string
	IsNarrowed      bool
	MsgID           string
	CreatedAt       time.Time
}

// ListReadableArtifacts lists the artifact versions recipientID holds a key for.
func (s *Store) ListReadableArtifacts(ctx context.Context, boardID, recipientID string) ([]ArtifactMeta, error) {
	var out []ArtifactMeta
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT a.name, a.version, a.content_type, a.size_bytes, a.plaintext_sha384, a.is_narrowed, a.msg_id, a.created_at
			FROM board_artifacts a
			JOIN board_artifact_keys k ON k.board_id = a.board_id AND k.name = a.name AND k.version = a.version
			WHERE a.board_id = $1 AND k.recipient_id = $2 ORDER BY a.name, a.version`, boardID, recipientID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var m ArtifactMeta
			if err := rows.Scan(&m.Name, &m.Version, &m.ContentType, &m.SizeBytes, &m.PlaintextSHA384, &m.IsNarrowed, &m.MsgID, &m.CreatedAt); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// ArtifactKeys returns every stored wrapped key of one artifact version.
func (s *Store) ArtifactKeys(ctx context.Context, boardID, name string, version int32) ([]BoardWrappedKey, error) {
	var out []BoardWrappedKey
	err := s.scoped(ctx, func(tx dbtx, _ string) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT recipient_id, kem_id, key_version, wrapped_dek FROM board_artifact_keys
			WHERE board_id = $1 AND name = $2 AND version = $3 ORDER BY recipient_id`, boardID, name, version)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var k BoardWrappedKey
			var kem int
			if err := rows.Scan(&k.RecipientID, &kem, &k.KeyVersion, &k.WrappedDEK); err != nil {
				return err
			}
			k.KEMID = uint16(kem)
			out = append(out, k)
		}
		return rows.Err()
	})
	return out, err
}

// ArtifactRewrap is a re-wrapped key for one artifact version.
type ArtifactRewrap struct {
	Name    string
	Version int32
	Key     BoardWrappedKey
}

// InviteBoardMember adds a member and stores the history re-wraps in one
// transaction. granterRecipientID is the inviter's (unversioned) recipient ID:
// the store inserts a re-wrap only for non-narrowed items the inviter itself
// holds a key for, so a grant can never reach beyond what the inviter can read.
// It returns how many message and artifact keys were stored.
func (s *Store) InviteBoardMember(ctx context.Context, boardID string, m BoardMember, granterRecipientID string,
	msgKeys map[string]BoardWrappedKey, artKeys []ArtifactRewrap) (msgs, arts int, err error) {
	err = s.scoped(ctx, func(tx dbtx, _ string) error {
		b, err := scanBoard(tx.QueryRowContext(ctx, `SELECT `+boardCols+` FROM boards WHERE id = $1 FOR SHARE`, boardID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBoardNotFound
		}
		if err != nil {
			return err
		}
		if b.Status != BoardOpen {
			return ErrBoardClosed
		}
		if err := insertMember(ctx, tx, b.TenantID, boardID, m); err != nil {
			return err
		}
		for msgID, k := range msgKeys {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO board_message_keys (board_id, msg_id, tenant_id, recipient_id, kem_id, key_version, wrapped_dek)
				SELECT m.board_id, m.msg_id, m.tenant_id, $3, $4, $5, $6 FROM board_messages m
				WHERE m.board_id = $1 AND m.msg_id = $2 AND NOT m.is_narrowed
				  AND EXISTS (SELECT 1 FROM board_message_keys g WHERE g.board_id = m.board_id AND g.msg_id = m.msg_id AND g.recipient_id = $7)
				ON CONFLICT DO NOTHING`,
				boardID, msgID, k.RecipientID, int(k.KEMID), k.KeyVersion, k.WrappedDEK, granterRecipientID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				var already bool
				if err := tx.QueryRowContext(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM board_messages m
						WHERE m.board_id = $1 AND m.msg_id = $2 AND NOT m.is_narrowed
						  AND EXISTS (SELECT 1 FROM board_message_keys g WHERE g.board_id = m.board_id AND g.msg_id = m.msg_id AND g.recipient_id = $3)
						  AND EXISTS (SELECT 1 FROM board_message_keys t WHERE t.board_id = m.board_id AND t.msg_id = m.msg_id AND t.recipient_id = $4)
					)`, boardID, msgID, granterRecipientID, k.RecipientID).Scan(&already); err != nil {
					return err
				}
				if !already {
					return fmt.Errorf("%w: message %s cannot be re-wrapped", ErrBoardNotFound, msgID)
				}
				continue
			}
			msgs++
		}
		for _, a := range artKeys {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO board_artifact_keys (board_id, name, version, tenant_id, recipient_id, kem_id, key_version, wrapped_dek)
				SELECT x.board_id, x.name, x.version, x.tenant_id, $4, $5, $6, $7 FROM board_artifacts x
				WHERE x.board_id = $1 AND x.name = $2 AND x.version = $3 AND NOT x.is_narrowed
				  AND EXISTS (SELECT 1 FROM board_artifact_keys g WHERE g.board_id = x.board_id AND g.name = x.name
				              AND g.version = x.version AND g.recipient_id = $8)
				ON CONFLICT DO NOTHING`,
				boardID, a.Name, a.Version, a.Key.RecipientID, int(a.Key.KEMID), a.Key.KeyVersion, a.Key.WrappedDEK, granterRecipientID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				var already bool
				if err := tx.QueryRowContext(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM board_artifacts x
						WHERE x.board_id = $1 AND x.name = $2 AND x.version = $3 AND NOT x.is_narrowed
						  AND EXISTS (SELECT 1 FROM board_artifact_keys g WHERE g.board_id = x.board_id AND g.name = x.name
						              AND g.version = x.version AND g.recipient_id = $4)
						  AND EXISTS (SELECT 1 FROM board_artifact_keys t WHERE t.board_id = x.board_id AND t.name = x.name
						              AND t.version = x.version AND t.recipient_id = $5)
					)`, boardID, a.Name, a.Version, granterRecipientID, a.Key.RecipientID).Scan(&already); err != nil {
					return err
				}
				if !already {
					return fmt.Errorf("%w: artifact %s@%d cannot be re-wrapped", ErrBoardNotFound, a.Name, a.Version)
				}
				continue
			}
			arts++
		}
		return nil
	})
	return msgs, arts, err
}
