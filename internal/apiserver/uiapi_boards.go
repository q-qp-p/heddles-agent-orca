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

package apiserver

// UI Agent Boards API (:8083), plans/agent-boards.md §9.3.
//
// Always-on governance invariants:
//   - Human audit decryption (RoleViewer) and human steering / pause / resume /
//     close (RoleRunner) are ALWAYS available to authorized humans. There is no
//     configuration flag, CRD field, env var, or parameter to disable them.
//   - The Tenant Audit ML-KEM private key is unsealed strictly in memory inside
//     this file via BoardsRuntime.Provisioner.OpenTenantAuditKey. It is never
//     returned in any response, never logged, and never sent to :8082,
//     model-router, or any sandbox.
//   - Audit events record only IDs, counts, and byte sizes — never plaintext.

import (
	"context"
	"crypto/hpke"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/boardcrypto"
	"github.com/heddles/agent-orca/internal/boards"
	"github.com/heddles/agent-orca/internal/postgresql"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const (
	kindBoard                 = "Board"
	boardSignatureAlg         = "ml-dsa-87"
	boardActionResume         = "resume"
	uiBoardStreamWindow       = sseWriteIdleTimeout
	uiBoardKeepaliveInterval  = 20 * time.Second
	maxHumanBoardMessageBytes = 4 << 20
	maxUIBoardMessagesLimit   = 500
	defaultUIBoardMsgLimit    = 200
)

// uiBoardStore is the slice of *postgresql.Store used by the UI boards API.
type uiBoardStore interface {
	GetBoard(ctx context.Context, boardID string) (*postgresql.Board, error)
	ListBoards(ctx context.Context, f postgresql.BoardFilter) ([]postgresql.Board, error)
	SetBoardStatus(ctx context.Context, boardID, status string) error
	ListBoardMembers(ctx context.Context, boardID string) ([]postgresql.BoardMember, error)
	AppendBoardMessage(ctx context.Context, boardID string, m postgresql.BoardMessage, keys []postgresql.BoardWrappedKey) (int64, error)
	ListReadableMessages(ctx context.Context, boardID, recipientID string, sinceSeq int64, limit int) ([]postgresql.ReadableMessage, error)
	MessageKeys(ctx context.Context, boardID string, msgIDs []string) (map[string][]postgresql.BoardWrappedKey, error)
	ListReadableArtifacts(ctx context.Context, boardID, recipientID string) ([]postgresql.ArtifactMeta, error)
	GetReadableArtifact(ctx context.Context, boardID, name string, version int32, recipientID string) (*postgresql.ReadableArtifact, error)
	ArtifactKeys(ctx context.Context, boardID, name string, version int32) ([]postgresql.BoardWrappedKey, error)
	ListBoardWakes(ctx context.Context, boardID string, limit int) ([]postgresql.BoardWake, error)
	ListActiveBoardWakes(ctx context.Context, boardID string) ([]postgresql.BoardWake, error)
}

var _ uiBoardStore = (*postgresql.Store)(nil)

func (s *UIServer) boardsStore() uiBoardStore {
	if s.boardStore != nil {
		return s.boardStore
	}
	if s.pgStore != nil {
		return s.pgStore
	}
	return nil
}

// uiRequestTimeoutMiddleware applies uiAPIRequestTimeout to normal requests
// while giving long-lived board SSE streams (/api/boards/{ns}/{id}/stream)
// uiBoardStreamWindow instead of cutting them off at 60s.
func uiRequestTimeoutMiddleware(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := timeout
		if isUIBoardStreamRequest(r) {
			t = uiBoardStreamWindow
		}
		ctx, cancel := context.WithTimeout(r.Context(), t)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isUIBoardStreamRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/boards/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] == "stream"
}

func (s *UIServer) registerBoardRoutes(mux *http.ServeMux) {
	s.RegisterBoardRoutes(mux, "/api/boards")
}

// RegisterBoardRoutes mounts the human audit & steering board endpoints under
// prefix (e.g. "/api/boards" on :8083 or "/v1/boards" on :8084).
func (s *UIServer) RegisterBoardRoutes(mux *http.ServeMux, prefix string) {
	prefix = strings.TrimRight(prefix, "/")
	mux.HandleFunc(prefix, s.handleUIBoardsCollection)
	mux.HandleFunc(prefix+"/", func(w http.ResponseWriter, r *http.Request) {
		s.handleUIBoardsSubresourceWithPrefix(w, r, prefix+"/")
	})
}

func auditRecipientBase(tenantID string) string {
	return "audit:" + tenantID
}

func writeUIBoardError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func (s *UIServer) requireBoardsReady(w http.ResponseWriter, needHumanGateway bool) (uiBoardStore, bool) {
	store := s.boardsStore()
	if s.boards == nil || s.boards.Provisioner == nil || s.boards.CA == nil || store == nil {
		writeUIBoardError(w, http.StatusServiceUnavailable, "agent boards are not available on this platform")
		return nil, false
	}
	if needHumanGateway && s.boards.HumanGateway == nil {
		writeUIBoardError(w, http.StatusServiceUnavailable, "agent boards human gateway is not available")
		return nil, false
	}
	return store, true
}

// ---- UI wire types ----

type uiBoardSummary struct {
	ID                string     `json:"id"`
	TenantID          string     `json:"tenantId"`
	Namespace         string     `json:"namespace"`
	Name              string     `json:"name,omitempty"`
	Topic             string     `json:"topic"`
	Kind              string     `json:"kind"`
	RootRunID         string     `json:"rootRunId,omitempty"`
	WorkflowName      string     `json:"workflowName,omitempty"`
	CreatedByType     string     `json:"createdByType"`
	CreatedByID       string     `json:"createdById"`
	Status            string     `json:"status"`
	MaxWakes          int32      `json:"maxWakes"`
	WakeCount         int32      `json:"wakeCount"`
	BudgetMaxUSD      float64    `json:"budgetMaxUsd,omitempty"`
	SpentUSD          float64    `json:"spentUsd,omitempty"`
	IdleSandboxTTLSec int32      `json:"idleSandboxTtlSec"`
	NextSeq           int64      `json:"nextSeq"`
	MemberCount       int        `json:"memberCount"`
	ActiveRunCount    int        `json:"activeRunCount"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	ClosedAt          *time.Time `json:"closedAt,omitempty"`
}

type uiBoardMember struct {
	Agent           string    `json:"agent"`
	Namespace       string    `json:"namespace"`
	AgentName       string    `json:"agentName"`
	Role            string    `json:"role"`
	AddedBy         string    `json:"addedBy"`
	SandboxName     string    `json:"sandboxName,omitempty"`
	LastRunID       string    `json:"lastRunId,omitempty"`
	LastReadSeq     int64     `json:"lastReadSeq"`
	ActiveWakeRunID string    `json:"activeWakeRunId,omitempty"`
	JoinedAt        time.Time `json:"joinedAt"`
}

type uiBoardWake struct {
	ID           string     `json:"id"`
	Agent        string     `json:"agent"`
	Namespace    string     `json:"namespace"`
	AgentName    string     `json:"agentName"`
	TriggerMsgID string     `json:"triggerMsgId"`
	RunID        string     `json:"runId,omitempty"`
	Status       string     `json:"status"`
	Reason       string     `json:"reason,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	CompletedAt  *time.Time `json:"completedAt,omitempty"`
}

type uiBoardMessage struct {
	BoardID         string                    `json:"boardId,omitempty"`
	Seq             int64                     `json:"seq"`
	MsgID           string                    `json:"msgId"`
	SenderType      string                    `json:"senderType"`
	SenderID        string                    `json:"senderId"`
	SenderRunID     string                    `json:"senderRunId,omitempty"`
	Recipients      []string                  `json:"recipients,omitempty"`
	IsNarrowed      bool                      `json:"isNarrowed"`
	Body            string                    `json:"body"`
	Artifacts       []boardcrypto.ArtifactRef `json:"artifacts,omitempty"`
	Verified        bool                      `json:"verified"`
	VerifyError     string                    `json:"verifyError,omitempty"`
	SignatureAlg    string                    `json:"signatureAlg"`
	ProvenanceLabel string                    `json:"provenanceLabel"`
	CreatedAt       time.Time                 `json:"createdAt"`
}

type uiBoardDetail struct {
	Board     uiBoardSummary     `json:"board"`
	Members   []uiBoardMember    `json:"members"`
	Messages  []uiBoardMessage   `json:"messages"`
	Artifacts []wireArtifactMeta `json:"artifacts"`
	Wakes     []uiBoardWake      `json:"wakes"`
}

type uiDecryptedArtifact struct {
	BoardID         string    `json:"boardId"`
	Name            string    `json:"name"`
	Version         int32     `json:"version"`
	ContentType     string    `json:"contentType"`
	SizeBytes       int64     `json:"sizeBytes"`
	PlaintextSHA384 string    `json:"plaintextSha384"`
	IsNarrowed      bool      `json:"isNarrowed"`
	MsgID           string    `json:"msgId,omitempty"`
	SenderType      string    `json:"senderType"`
	SenderID        string    `json:"senderId"`
	SenderRunID     string    `json:"senderRunId,omitempty"`
	Recipients      []string  `json:"recipients,omitempty"`
	Content         string    `json:"content"`
	Encoding        string    `json:"encoding"`
	Verified        bool      `json:"verified"`
	VerifyError     string    `json:"verifyError,omitempty"`
	SignatureAlg    string    `json:"signatureAlg"`
	ProvenanceLabel string    `json:"provenanceLabel"`
	CreatedAt       time.Time `json:"createdAt"`
}

// appendMissingWakes adds the wakes in extra that are not already in wakes.
func appendMissingWakes(wakes, extra []postgresql.BoardWake) []postgresql.BoardWake {
	seen := make(map[string]bool, len(wakes))
	for _, w := range wakes {
		seen[w.ID] = true
	}
	for _, w := range extra {
		if !seen[w.ID] {
			wakes = append(wakes, w)
		}
	}
	return wakes
}

// toUIBoardSummary builds the list/detail summary. ActiveRunCount counts members
// with a board-wake run in flight, so the UI can tell working from idle.
func toUIBoardSummary(b postgresql.Board, members []postgresql.BoardMember) uiBoardSummary {
	memberCount := len(members)
	active := 0
	for _, m := range members {
		if m.ActiveWakeRunID != "" {
			active++
		}
	}
	return uiBoardSummary{
		ID: b.ID, TenantID: b.TenantID, Namespace: b.Namespace, Name: b.Name, Topic: b.Topic, Kind: b.Kind,
		RootRunID: b.RootRunID, WorkflowName: b.WorkflowName, CreatedByType: b.CreatedByType, CreatedByID: b.CreatedByID,
		Status: b.Status, MaxWakes: b.MaxWakes, WakeCount: b.WakeCount, BudgetMaxUSD: b.BudgetMaxUSD, SpentUSD: b.SpentUSD,
		IdleSandboxTTLSec: b.IdleSandboxTTLSec, NextSeq: b.NextSeq, MemberCount: memberCount, ActiveRunCount: active,
		CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt, ClosedAt: b.ClosedAt,
	}
}

func toUIBoardMembers(members []postgresql.BoardMember) []uiBoardMember {
	out := make([]uiBoardMember, 0, len(members))
	for _, m := range members {
		out = append(out, uiBoardMember{
			Agent: m.Namespace + "/" + m.AgentName, Namespace: m.Namespace, AgentName: m.AgentName,
			Role: m.Role, AddedBy: m.AddedBy, SandboxName: m.SandboxName, LastRunID: m.LastRunID,
			LastReadSeq: m.LastReadSeq, ActiveWakeRunID: m.ActiveWakeRunID, JoinedAt: m.JoinedAt,
		})
	}
	return out
}

func toUIBoardWakes(wakes []postgresql.BoardWake) []uiBoardWake {
	out := make([]uiBoardWake, 0, len(wakes))
	for _, w := range wakes {
		out = append(out, uiBoardWake{
			ID: w.ID, Agent: w.Namespace + "/" + w.AgentName, Namespace: w.Namespace, AgentName: w.AgentName,
			TriggerMsgID: w.TriggerMsgID, RunID: w.RunID, Status: w.Status, Reason: w.Reason,
			CreatedAt: w.CreatedAt, CompletedAt: w.CompletedAt,
		})
	}
	return out
}

func toUIArtifactMetas(items []postgresql.ArtifactMeta) []wireArtifactMeta {
	out := make([]wireArtifactMeta, 0, len(items))
	for _, a := range items {
		out = append(out, wireArtifactMeta{
			Name: a.Name, Version: a.Version, ContentType: a.ContentType, SizeBytes: a.SizeBytes,
			PlaintextSHA384: a.PlaintextSHA384, IsNarrowed: a.IsNarrowed, MsgID: a.MsgID, CreatedAt: a.CreatedAt,
		})
	}
	return out
}

// ---- routing ----

func (s *UIServer) handleUIBoardsCollection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.handleUIListBoards(w, r)
}

func (s *UIServer) handleUIBoardsSubresourceWithPrefix(w http.ResponseWriter, r *http.Request, prefix string) {
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		writeUIBoardError(w, http.StatusNotFound, "not found")
		return
	}
	ns, boardID := parts[0], parts[1]
	tail := parts[2:]

	switch len(tail) {
	case 0:
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleUIGetBoard(w, r, ns, boardID)
	case 1:
		switch tail[0] {
		case "stream":
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUIBoardStream(w, r, ns, boardID)
		case "messages":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUIPostBoardMessage(w, r, ns, boardID)
		case "pause":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUIPauseBoard(w, r, ns, boardID)
		case boardActionResume:
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUIResumeBoard(w, r, ns, boardID)
		case "close":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUICloseBoard(w, r, ns, boardID)
		default:
			writeUIBoardError(w, http.StatusNotFound, "not found")
		}
	case 2:
		if tail[0] == boardSubArtifacts && tail[1] != "" {
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.handleUIGetBoardArtifact(w, r, ns, boardID, tail[1])
			return
		}
		writeUIBoardError(w, http.StatusNotFound, "not found")
	default:
		writeUIBoardError(w, http.StatusNotFound, "not found")
	}
}

// ---- tenant-scoped board lookup ----

func (s *UIServer) loadUIBoard(w http.ResponseWriter, r *http.Request, store uiBoardStore, ns, boardID string) (*postgresql.Board, context.Context, bool) {
	if !namespaceAllowed(r.Context(), ns) {
		writeUIBoardError(w, http.StatusNotFound, "board not found")
		return nil, nil, false
	}
	storeCtx := pgScope(r.Context())
	b, err := store.GetBoard(storeCtx, boardID)
	if err != nil {
		if errors.Is(err, postgresql.ErrBoardNotFound) {
			writeUIBoardError(w, http.StatusNotFound, "board not found")
			return nil, nil, false
		}
		slog.Error("loading board for UI", "board", boardID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board")
		return nil, nil, false
	}
	if b.Namespace != ns {
		writeUIBoardError(w, http.StatusNotFound, "board not found")
		return nil, nil, false
	}
	if t, ok := TenantFromContext(r.Context()); ok && t != nil && b.TenantID != t.TenantID {
		writeUIBoardError(w, http.StatusNotFound, "board not found")
		return nil, nil, false
	}
	return b, storeCtx, true
}

// ---- Tenant Audit decryption helpers (in-memory only, never exported) ----

// auditKeyCache holds unsealed Tenant Audit private keys strictly for the
// lifetime of a single HTTP request or SSE stream.
type auditKeyCache struct {
	prov     *boards.Provisioner
	tenantID string
	keys     map[int32]hpke.PrivateKey
}

func newAuditKeyCache(prov *boards.Provisioner, tenantID string) *auditKeyCache {
	return &auditKeyCache{prov: prov, tenantID: tenantID, keys: map[int32]hpke.PrivateKey{}}
}

func (c *auditKeyCache) keyFor(ctx context.Context, version int32) (hpke.PrivateKey, error) {
	if k, ok := c.keys[version]; ok {
		return k, nil
	}
	// SECURITY INVARIANT: OpenTenantAuditKey is called ONLY here in :8083 and
	// the private key stays strictly in memory for audit decryption.
	k, _, err := c.prov.OpenTenantAuditKey(ctx, c.tenantID, version)
	if err != nil {
		return nil, err
	}
	c.keys[version] = k
	return k, nil
}

func extractDisplayRecipients(headerRecipients []string) []string {
	out := make([]string, 0, len(headerRecipients))
	for _, rid := range headerRecipients {
		base, _, err := splitVersioned(rid)
		if err != nil {
			continue
		}
		if ref, ok := strings.CutPrefix(base, "agent:"); ok {
			out = append(out, ref)
		}
	}
	return out
}

func provenanceLabelFor(senderType, senderID, senderRunID string, verified bool) string {
	prefix := ""
	if !verified {
		prefix = "Unverified "
	}
	switch senderType {
	case boardcrypto.SenderHuman:
		if senderID != "" {
			return prefix + "Human " + senderID + " (via operator gateway)"
		}
		return prefix + "Human (via operator gateway)"
	case boardcrypto.SenderAgent:
		if senderRunID != "" {
			return fmt.Sprintf("%sAgent %s (run %s)", prefix, senderID, senderRunID)
		}
		return prefix + "Agent " + senderID
	default:
		return prefix + senderID
	}
}

func buildSignedEnvelope(header, ct, sig, certBytes []byte, storedKeys []postgresql.BoardWrappedKey) (*boardcrypto.Envelope, error) {
	h, err := boardcrypto.DecodeHeader(header)
	if err != nil {
		return nil, fmt.Errorf("decoding header: %w", err)
	}
	cert, err := boardcrypto.DecodeCert(certBytes)
	if err != nil {
		return nil, fmt.Errorf("decoding sender cert: %w", err)
	}
	inHeader := make(map[string]bool, len(h.Recipients))
	for _, rid := range h.Recipients {
		inHeader[rid] = true
	}
	signedKeys := make([]boardcrypto.WrappedKey, 0, len(h.Recipients))
	for _, k := range storedKeys {
		vid := versioned(k.RecipientID, k.KeyVersion)
		if inHeader[vid] {
			signedKeys = append(signedKeys, boardcrypto.WrappedKey{
				RecipientID: vid,
				KEMID:       k.KEMID,
				KeyVersion:  k.KeyVersion,
				WrappedDEK:  k.WrappedDEK,
			})
		}
	}
	return &boardcrypto.Envelope{
		HeaderBytes: header,
		Ciphertext:  ct,
		WrappedKeys: signedKeys,
		Signature:   sig,
		SenderCert:  cert,
	}, nil
}

func (s *UIServer) decryptBoardMessage(
	ctx context.Context,
	cache *auditKeyCache,
	b *postgresql.Board,
	m postgresql.ReadableMessage,
	storedKeys []postgresql.BoardWrappedKey,
) uiBoardMessage {
	fail := func(err error) uiBoardMessage {
		return uiBoardMessage{
			Seq:             m.Seq,
			MsgID:           m.MsgID,
			SenderType:      m.SenderType,
			SenderID:        m.SenderID,
			SenderRunID:     m.SenderRunID,
			IsNarrowed:      m.IsNarrowed,
			Verified:        false,
			VerifyError:     err.Error(),
			SignatureAlg:    boardSignatureAlg,
			ProvenanceLabel: provenanceLabelFor(m.SenderType, m.SenderID, m.SenderRunID, false),
			CreatedAt:       m.CreatedAt,
		}
	}

	env, err := buildSignedEnvelope(m.CanonicalHeader, m.Ciphertext, m.Signature, m.SenderCert, storedKeys)
	if err != nil {
		return fail(err)
	}
	auditKey, err := cache.keyFor(ctx, m.Key.KeyVersion)
	if err != nil {
		return fail(fmt.Errorf("unsealing tenant audit key v%d: %w", m.Key.KeyVersion, err))
	}
	selfID := boardcrypto.AuditRecipientID(b.TenantID, m.Key.KeyVersion)
	pt, hdr, err := boardcrypto.Open(env, boardcrypto.OpenParams{
		CAPub:    s.boards.CA.PublicKey(),
		TenantID: b.TenantID,
		BoardID:  b.ID,
		SelfID:   selfID,
		SelfKey:  auditKey,
	})
	if err != nil {
		return fail(err)
	}
	if hdr.Kind != boardcrypto.KindMessage {
		return fail(fmt.Errorf("unexpected envelope kind %q", hdr.Kind))
	}
	return uiBoardMessage{
		Seq:             m.Seq,
		MsgID:           m.MsgID,
		SenderType:      hdr.SenderType,
		SenderID:        hdr.SenderID,
		SenderRunID:     hdr.SenderRun,
		Recipients:      extractDisplayRecipients(hdr.Recipients),
		IsNarrowed:      hdr.IsNarrowed,
		Body:            string(pt),
		Artifacts:       hdr.Artifacts,
		Verified:        true,
		SignatureAlg:    boardSignatureAlg,
		ProvenanceLabel: provenanceLabelFor(hdr.SenderType, hdr.SenderID, hdr.SenderRun, true),
		CreatedAt:       m.CreatedAt,
	}
}

func (s *UIServer) fetchDecryptedMessages(
	ctx context.Context,
	store uiBoardStore,
	cache *auditKeyCache,
	b *postgresql.Board,
	sinceSeq int64,
	limit int,
) ([]uiBoardMessage, error) {
	raw, err := store.ListReadableMessages(ctx, b.ID, auditRecipientBase(b.TenantID), sinceSeq, limit)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return []uiBoardMessage{}, nil
	}
	ids := make([]string, len(raw))
	for i, m := range raw {
		ids[i] = m.MsgID
	}
	allKeys, err := store.MessageKeys(ctx, b.ID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]uiBoardMessage, 0, len(raw))
	for _, m := range raw {
		out = append(out, s.decryptBoardMessage(ctx, cache, b, m, allKeys[m.MsgID]))
	}
	return out, nil
}

// ---- Endpoint 1: GET /api/boards (RoleViewer) ----

func (s *UIServer) handleUIListBoards(w http.ResponseWriter, r *http.Request) {
	if !requireViewer(w, r) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && status != postgresql.BoardOpen && status != postgresql.BoardPaused && status != postgresql.BoardClosed {
		writeUIBoardError(w, http.StatusBadRequest, "invalid status filter")
		return
	}
	limit, err := parseNonNegInt(q.Get("limit"), 100)
	if err != nil || limit > 500 {
		writeUIBoardError(w, http.StatusBadRequest, "bad limit")
		return
	}
	ns := q.Get("namespace")
	filter := postgresql.BoardFilter{
		Namespace:    ns,
		Status:       status,
		RootRunID:    q.Get("rootRunId"),
		WorkflowName: q.Get("workflowName"),
		Limit:        limit,
	}
	if t, hasTenant := TenantFromContext(r.Context()); hasTenant && t != nil {
		if ns != "" && !namespaceAllowed(r.Context(), ns) {
			writeUIBoardError(w, http.StatusNotFound, "namespace not found")
			return
		}
		filter.TenantID = t.TenantID
		filter.Namespaces = tenantNamespaces(t)
		if len(filter.Namespaces) == 0 {
			writeBoardJSON(w, http.StatusOK, map[string]any{"boards": []uiBoardSummary{}})
			return
		}
	}
	storeCtx := pgScope(r.Context())
	items, err := store.ListBoards(storeCtx, filter)
	if err != nil {
		slog.Error("listing boards for UI", "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to list boards")
		return
	}
	out := make([]uiBoardSummary, 0, len(items))
	for _, b := range items {
		if !namespaceAllowed(r.Context(), b.Namespace) {
			continue
		}
		if t, hasTenant := TenantFromContext(r.Context()); hasTenant && t != nil && b.TenantID != t.TenantID {
			continue
		}
		members, merr := store.ListBoardMembers(storeCtx, b.ID)
		if merr != nil {
			slog.Warn("listing board members for summary", "board", b.ID, "err", merr)
		}
		out = append(out, toUIBoardSummary(b, members))
	}
	writeBoardJSON(w, http.StatusOK, map[string]any{"boards": out})
}

// ---- Endpoint 2: GET /api/boards/{ns}/{id} (RoleViewer) ----

func (s *UIServer) handleUIGetBoard(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireViewer(w, r) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	sinceSeq, err := parseNonNegInt64(r.URL.Query().Get("since"), 0)
	if err != nil {
		writeUIBoardError(w, http.StatusBadRequest, "bad since parameter")
		return
	}
	limit, err := parseNonNegInt(r.URL.Query().Get("limit"), defaultUIBoardMsgLimit)
	if err != nil || limit > maxUIBoardMessagesLimit {
		writeUIBoardError(w, http.StatusBadRequest, "bad limit parameter")
		return
	}

	members, err := store.ListBoardMembers(storeCtx, b.ID)
	if err != nil {
		slog.Error("listing board members for UI", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board members")
		return
	}
	wakes, err := store.ListBoardWakes(storeCtx, b.ID, 100)
	if err != nil {
		slog.Error("listing board wakes for UI", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board wakes")
		return
	}
	// A long run's wake can be older than the recent rows above.
	activeWakes, err := store.ListActiveBoardWakes(storeCtx, b.ID)
	if err != nil {
		slog.Error("listing active board wakes for UI", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board wakes")
		return
	}
	wakes = appendMissingWakes(wakes, activeWakes)
	artifacts, err := store.ListReadableArtifacts(storeCtx, b.ID, auditRecipientBase(b.TenantID))
	if err != nil {
		slog.Error("listing board artifacts for UI", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board artifacts")
		return
	}

	cache := newAuditKeyCache(s.boards.Provisioner, b.TenantID)
	messages, err := s.fetchDecryptedMessages(storeCtx, store, cache, b, sinceSeq, limit)
	if err != nil {
		slog.Error("loading board messages for UI", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board messages")
		return
	}

	writeBoardJSON(w, http.StatusOK, uiBoardDetail{
		Board:     toUIBoardSummary(*b, members),
		Members:   toUIBoardMembers(members),
		Messages:  messages,
		Artifacts: toUIArtifactMetas(artifacts),
		Wakes:     toUIBoardWakes(wakes),
	})
}

// ---- Endpoint 3: GET /api/boards/{ns}/{id}/stream (RoleViewer) ----

func (s *UIServer) handleUIBoardStream(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireViewer(w, r) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}

	rawSince := r.URL.Query().Get("since")
	if rawSince == "" {
		rawSince = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	lastSeq, err := parseNonNegInt64(rawSince, 0)
	if err != nil {
		writeUIBoardError(w, http.StatusBadRequest, "bad since or Last-Event-ID")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeUIBoardError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	flusher = newRollingDeadlineFlusher(w, r, flusher, sseWriteIdleTimeout)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ctx := r.Context()
	var events <-chan boards.Event
	if s.boards.Notifier != nil {
		ch, cancel, serr := s.boards.Notifier.Subscribe(ctx, b.TenantID, b.ID)
		if serr != nil {
			slog.Warn("board UI SSE subscribe failed, using polling fallback", "board", b.ID, "err", serr)
		} else {
			events = ch
			defer cancel()
		}
	}

	cache := newAuditKeyCache(s.boards.Provisioner, b.TenantID)
	emitCatchup := func() bool {
		msgs, ferr := s.fetchDecryptedMessages(storeCtx, store, cache, b, lastSeq, 100)
		if ferr != nil {
			if ctx.Err() != nil {
				return false
			}
			slog.Warn("fetching board stream messages failed", "board", b.ID, "err", ferr)
			return true
		}
		for _, msg := range msgs {
			if err := writeBoardSSEMessage(w, msg); err != nil {
				return false
			}
			if msg.Seq > lastSeq {
				lastSeq = msg.Seq
			}
		}
		if len(msgs) > 0 {
			flusher.Flush()
		}
		return true
	}

	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()
	if !emitCatchup() {
		return
	}

	pollTicker := time.NewTicker(boardPollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(uiBoardKeepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-events:
			if !emitCatchup() {
				return
			}
		case <-pollTicker.C:
			if !emitCatchup() {
				return
			}
		case <-keepaliveTicker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeBoardSSEMessage(w http.ResponseWriter, msg uiBoardMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return nil
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: message\ndata: %s\n\n", msg.Seq, data)
	return err
}

// ---- Endpoint 4: GET /api/boards/{ns}/{id}/artifacts/{name} (RoleViewer) ----

func (s *UIServer) handleUIGetBoardArtifact(w http.ResponseWriter, r *http.Request, ns, boardID, name string) {
	if !requireViewer(w, r) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	if err := validateArtifactName(name); err != nil {
		writeUIBoardError(w, http.StatusBadRequest, "invalid artifact name")
		return
	}
	version, err := parseNonNegInt32(r.URL.Query().Get("version"), 0)
	if err != nil {
		writeUIBoardError(w, http.StatusBadRequest, "bad version parameter")
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	art, err := store.GetReadableArtifact(storeCtx, b.ID, name, version, auditRecipientBase(b.TenantID))
	if err != nil {
		if errors.Is(err, postgresql.ErrBoardNotFound) {
			writeUIBoardError(w, http.StatusNotFound, "artifact not found")
			return
		}
		slog.Error("loading board artifact for UI", "board", b.ID, "artifact", name, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load artifact")
		return
	}
	allKeys, err := store.ArtifactKeys(storeCtx, b.ID, art.Name, art.Version)
	if err != nil {
		slog.Error("loading board artifact keys for UI", "board", b.ID, "artifact", name, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load artifact keys")
		return
	}
	cache := newAuditKeyCache(s.boards.Provisioner, b.TenantID)
	resp := s.decryptBoardArtifact(storeCtx, cache, b, art, allKeys)
	writeBoardJSON(w, http.StatusOK, resp)
}

func (s *UIServer) decryptBoardArtifact(
	ctx context.Context,
	cache *auditKeyCache,
	b *postgresql.Board,
	art *postgresql.ReadableArtifact,
	storedKeys []postgresql.BoardWrappedKey,
) uiDecryptedArtifact {
	fail := func(err error) uiDecryptedArtifact {
		return uiDecryptedArtifact{
			BoardID:         art.BoardID,
			Name:            art.Name,
			Version:         art.Version,
			ContentType:     art.ContentType,
			SizeBytes:       art.SizeBytes,
			PlaintextSHA384: art.PlaintextSHA384,
			IsNarrowed:      art.IsNarrowed,
			MsgID:           art.MsgID,
			Verified:        false,
			VerifyError:     err.Error(),
			SignatureAlg:    boardSignatureAlg,
			ProvenanceLabel: provenanceLabelFor("", "", "", false),
			CreatedAt:       art.CreatedAt,
		}
	}

	env, err := buildSignedEnvelope(art.CanonicalHeader, art.Ciphertext, art.Signature, art.SenderCert, storedKeys)
	if err != nil {
		return fail(err)
	}
	auditKey, err := cache.keyFor(ctx, art.Key.KeyVersion)
	if err != nil {
		return fail(fmt.Errorf("unsealing tenant audit key v%d: %w", art.Key.KeyVersion, err))
	}
	selfID := boardcrypto.AuditRecipientID(b.TenantID, art.Key.KeyVersion)
	pt, hdr, err := boardcrypto.Open(env, boardcrypto.OpenParams{
		CAPub:    s.boards.CA.PublicKey(),
		TenantID: b.TenantID,
		BoardID:  b.ID,
		SelfID:   selfID,
		SelfKey:  auditKey,
	})
	if err != nil {
		return fail(err)
	}
	if hdr.Kind != boardcrypto.KindArtifact {
		return fail(fmt.Errorf("unexpected envelope kind %q", hdr.Kind))
	}
	if hdr.PlaintextSHA384 != art.PlaintextSHA384 {
		return fail(errors.New("artifact digest mismatch"))
	}
	encoding := "utf-8"
	content := string(pt)
	if !utf8.Valid(pt) {
		encoding = "base64"
		content = base64.StdEncoding.EncodeToString(pt)
	}
	return uiDecryptedArtifact{
		BoardID:         art.BoardID,
		Name:            art.Name,
		Version:         art.Version,
		ContentType:     art.ContentType,
		SizeBytes:       art.SizeBytes,
		PlaintextSHA384: art.PlaintextSHA384,
		IsNarrowed:      hdr.IsNarrowed,
		MsgID:           art.MsgID,
		SenderType:      hdr.SenderType,
		SenderID:        hdr.SenderID,
		SenderRunID:     hdr.SenderRun,
		Recipients:      extractDisplayRecipients(hdr.Recipients),
		Content:         content,
		Encoding:        encoding,
		Verified:        true,
		SignatureAlg:    boardSignatureAlg,
		ProvenanceLabel: provenanceLabelFor(hdr.SenderType, hdr.SenderID, hdr.SenderRun, true),
		CreatedAt:       art.CreatedAt,
	}
}

// ---- Endpoint 5: POST /api/boards/{ns}/{id}/messages (RoleRunner) ----

func (s *UIServer) handleUIPostBoardMessage(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireRole(w, r, tenancy.RoleRunner) {
		return
	}
	store, ok := s.requireBoardsReady(w, true)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	if b.Status == postgresql.BoardClosed {
		writeUIBoardError(w, http.StatusConflict, "board is closed")
		return
	}

	var req struct {
		Body string   `json:"body"`
		To   []string `json:"to,omitempty"`
		Wake *bool    `json:"wake,omitempty"`
	}
	if err := readJSON(r, &req); err != nil {
		writeAPIErr(w, err)
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		writeUIBoardError(w, http.StatusBadRequest, "message body is required")
		return
	}
	if len(req.Body) > maxHumanBoardMessageBytes {
		writeUIBoardError(w, http.StatusRequestEntityTooLarge, "message body too large")
		return
	}

	members, err := store.ListBoardMembers(storeCtx, b.ID)
	if err != nil {
		slog.Error("listing board members for human post", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to load board members")
		return
	}

	targetMembers, isNarrowed, err := resolveHumanPostTargets(b.Namespace, members, req.To)
	if err != nil {
		writeUIBoardError(w, http.StatusBadRequest, err.Error())
		return
	}

	tc := s.boardTenantConfig(r.Context(), b.TenantID, b.Namespace)
	kem := boardsKEMForOptional(tc)
	scope := boards.TenantScope{DefaultPolicy: agentorcav1alpha1.BoardPolicyTenant, AllowedNamespaces: []string{b.Namespace}}
	if tc != nil {
		scope = boards.TenantScopeFromConfig(tc)
	}

	recipients, agentTo, err := s.resolveHumanPostRecipientCerts(storeCtx, r.Context(), b.TenantID, kem, scope, targetMembers)
	if err != nil {
		writeAPIErr(w, err)
		return
	}
	auditCert, err := s.boards.Provisioner.EnsureTenantAuditKey(storeCtx, s.boards.CA, b.TenantID, kem)
	if err != nil {
		slog.Error("ensuring tenant audit key for human post", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to resolve tenant audit key")
		return
	}
	recipients = append(recipients, auditCert)

	// Human identity is ALWAYS derived from the authenticated request context,
	// never from the request body.
	humanID := actorOf(r.Context())
	gwCert, err := s.boards.HumanGateway.CertFor(b.TenantID)
	if err != nil {
		slog.Error("issuing human gateway cert", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to sign message")
		return
	}

	now := time.Now().UTC()
	msgID := "msg-" + uuid.NewString()
	env, err := boardcrypto.Seal(boardcrypto.SealParams{
		Header: boardcrypto.CanonicalHeader{
			Kind:       boardcrypto.KindMessage,
			TenantID:   b.TenantID,
			BoardID:    b.ID,
			MsgID:      msgID,
			SenderType: boardcrypto.SenderHuman,
			SenderID:   humanID,
			SenderRun:  "",
			IsNarrowed: isNarrowed,
			Timestamp:  now,
		},
		Plaintext:  []byte(req.Body),
		Recipients: recipients,
		SenderCert: gwCert,
		SenderKey:  s.boards.HumanGateway.Key(),
		CAPub:      s.boards.CA.PublicKey(),
		Now:        now,
	})
	if err != nil {
		slog.Error("sealing human board message", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to seal message")
		return
	}

	hdr, _, err := boardcrypto.VerifyForWrite(env, boardcrypto.WriteParams{
		CAPub:              s.boards.CA.PublicKey(),
		TenantID:           b.TenantID,
		BoardID:            b.ID,
		ActiveAuditVersion: auditCert.KeyVersion,
		Now:                now,
	})
	if err != nil {
		slog.Error("verifying sealed human board message", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to verify sealed message")
		return
	}

	dbKeys, err := toStoredWrappedKeys(env.WrappedKeys)
	if err != nil {
		writeUIBoardError(w, http.StatusInternalServerError, "failed to prepare message keys")
		return
	}

	seq, err := store.AppendBoardMessage(storeCtx, b.ID, postgresql.BoardMessage{
		BoardID:         b.ID,
		MsgID:           hdr.MsgID,
		TenantID:        b.TenantID,
		SenderType:      hdr.SenderType,
		SenderID:        hdr.SenderID,
		SenderRunID:     hdr.SenderRun,
		RecipientsHash:  hdr.RecipientsHash,
		IsNarrowed:      hdr.IsNarrowed,
		CanonicalHeader: env.HeaderBytes,
		Ciphertext:      env.Ciphertext,
		Signature:       env.Signature,
		SenderCert:      env.SenderCert.Encode(),
	}, dbKeys)
	if err != nil {
		if errors.Is(err, postgresql.ErrBoardClosed) {
			writeUIBoardError(w, http.StatusConflict, "board is closed")
			return
		}
		slog.Error("storing human board message", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to store message")
		return
	}

	if s.boards.Notifier != nil {
		if pubErr := s.boards.Notifier.Publish(r.Context(), b.TenantID, boards.Event{
			BoardID: b.ID, Seq: seq, MsgID: msgID, To: agentTo,
		}); pubErr != nil {
			slog.Warn("publishing human board message wakeup", "board", b.ID, "err", pubErr)
		}
	}

	wake := true
	if req.Wake != nil {
		wake = *req.Wake
	}
	if s.boards.Wake != nil && wake && len(agentTo) > 0 {
		s.boards.Wake.MessagePosted(storeCtx, boards.MessageEvent{
			TenantID:   b.TenantID,
			BoardID:    b.ID,
			Seq:        seq,
			MsgID:      msgID,
			Sender:     humanID,
			SenderType: boardcrypto.SenderHuman,
			To:         agentTo,
			Wake:       true,
			IsNarrowed: isNarrowed,
		})
	}

	// Audit log records ONLY IDs, recipient counts, and byte sizes — NEVER plaintext.
	summary := fmt.Sprintf("posted message %s (seq %d, %d bytes, %d recipients, narrowed=%t, wake=%t)",
		msgID, seq, len(req.Body), len(agentTo), isNarrowed, wake)
	s.recordAudit(w, r, auditEventFor(postgresql.AuditBoardPost, kindBoard, b.Namespace, b.ID, "", summary))

	writeBoardJSON(w, http.StatusCreated, uiBoardMessage{
		BoardID:         b.ID,
		Seq:             seq,
		MsgID:           msgID,
		SenderType:      boardcrypto.SenderHuman,
		SenderID:        humanID,
		Recipients:      agentTo,
		IsNarrowed:      isNarrowed,
		Body:            req.Body,
		Verified:        true,
		SignatureAlg:    boardSignatureAlg,
		ProvenanceLabel: provenanceLabelFor(boardcrypto.SenderHuman, humanID, "", true),
		CreatedAt:       now,
	})
}

func resolveHumanPostTargets(defaultNS string, members []postgresql.BoardMember, to []string) ([]postgresql.BoardMember, bool, error) {
	if len(to) == 0 {
		return members, false, nil
	}
	byID := make(map[string]postgresql.BoardMember, len(members))
	for _, m := range members {
		byID[m.Namespace+"/"+m.AgentName] = m
	}
	targets := make([]postgresql.BoardMember, 0, len(to))
	seen := make(map[string]bool, len(to))
	for _, raw := range to {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		if !strings.Contains(ref, "/") {
			ref = defaultNS + "/" + ref
		}
		m, ok := byID[ref]
		if !ok {
			return nil, false, fmt.Errorf("recipient %q is not a board member", ref)
		}
		if !seen[ref] {
			seen[ref] = true
			targets = append(targets, m)
		}
	}
	if len(targets) == 0 {
		return members, false, nil
	}
	return targets, len(targets) < len(byID), nil
}

func (s *UIServer) resolveHumanPostRecipientCerts(
	storeCtx, crdCtx context.Context,
	tenantID, kem string,
	scope boards.TenantScope,
	targets []postgresql.BoardMember,
) ([]*boardcrypto.BoardIdentityCert, []string, error) {
	certs := make([]*boardcrypto.BoardIdentityCert, 0, len(targets)+1)
	agentTo := make([]string, 0, len(targets))
	for _, m := range targets {
		if s.crdClient != nil {
			var ag agentorcav1alpha1.Agent
			if err := s.crdClient.Get(crdCtx, client.ObjectKey{Namespace: m.Namespace, Name: m.AgentName}, &ag); err == nil {
				peer := boards.Peer{Namespace: m.Namespace, Name: m.AgentName, Boards: ag.Spec.Boards}
				if boards.EffectivePolicy(peer, scope.DefaultPolicy) == agentorcav1alpha1.BoardPolicyIsolated {
					return nil, nil, errf(http.StatusForbidden, "recipient %s/%s has isolated board policy", m.Namespace, m.AgentName)
				}
			} else if !apierrors.IsNotFound(err) {
				return nil, nil, err
			}
		}
		kc, err := s.boards.Provisioner.EnsureAgentKEMKey(storeCtx, s.boards.CA, tenantID, m.Namespace, m.AgentName, kem)
		if err != nil {
			return nil, nil, err
		}
		certs = append(certs, kc)
		agentTo = append(agentTo, m.Namespace+"/"+m.AgentName)
	}
	return certs, agentTo, nil
}

func toStoredWrappedKeys(keys []boardcrypto.WrappedKey) ([]postgresql.BoardWrappedKey, error) {
	out := make([]postgresql.BoardWrappedKey, 0, len(keys))
	for _, k := range keys {
		base, ver, err := splitVersioned(k.RecipientID)
		if err != nil {
			return nil, err
		}
		out = append(out, postgresql.BoardWrappedKey{
			RecipientID: base,
			KEMID:       k.KEMID,
			KeyVersion:  ver,
			WrappedDEK:  k.WrappedDEK,
		})
	}
	return out, nil
}

func boardsKEMForOptional(tc *agentorcav1alpha1.TenantConfig) string {
	if tc == nil {
		return agentorcav1alpha1.BoardKEMHybrid
	}
	return boardsKEM(tc)
}

func (s *UIServer) boardTenantConfig(ctx context.Context, tenantID, namespace string) *agentorcav1alpha1.TenantConfig {
	if s.crdClient == nil {
		return nil
	}
	var list agentorcav1alpha1.TenantConfigList
	if err := s.crdClient.List(ctx, &list); err != nil {
		return nil
	}
	for i := range list.Items {
		tc := &list.Items[i]
		if !tc.DeletionTimestamp.IsZero() {
			continue
		}
		if tenantID != "" && tenancy.TenantIDOf(tc) == tenantID {
			return tc
		}
	}
	for i := range list.Items {
		tc := &list.Items[i]
		if tc.DeletionTimestamp.IsZero() && slices.Contains(tc.Spec.AllowedNamespaces, namespace) {
			return tc
		}
	}
	return nil
}

// ---- Endpoint 6: POST /api/boards/{ns}/{id}/pause (RoleRunner) ----

func (s *UIServer) handleUIPauseBoard(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireRole(w, r, tenancy.RoleRunner) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	if b.Status == postgresql.BoardClosed {
		writeUIBoardError(w, http.StatusConflict, "board is closed")
		return
	}
	if err := store.SetBoardStatus(storeCtx, b.ID, postgresql.BoardPaused); err != nil {
		if errors.Is(err, postgresql.ErrBoardNotFound) {
			writeUIBoardError(w, http.StatusConflict, "board is closed")
			return
		}
		slog.Error("pausing board", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to pause board")
		return
	}
	s.recordAudit(w, r, auditEventFor(postgresql.AuditBoardPause, kindBoard, b.Namespace, b.ID, "", fmt.Sprintf("paused board %s", b.ID)))
	writeBoardJSON(w, http.StatusOK, map[string]any{"boardId": b.ID, "status": postgresql.BoardPaused})
}

// ---- Endpoint 7: POST /api/boards/{ns}/{id}/resume (RoleRunner) ----

func (s *UIServer) handleUIResumeBoard(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireRole(w, r, tenancy.RoleRunner) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	if b.Status == postgresql.BoardClosed {
		writeUIBoardError(w, http.StatusConflict, "board is closed")
		return
	}

	var req struct {
		WakeUnread bool `json:"wakeUnread,omitempty"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			writeUIBoardError(w, http.StatusBadRequest, "reading body")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &req); err != nil {
				writeUIBoardError(w, http.StatusBadRequest, "invalid JSON")
				return
			}
		}
	}

	if err := store.SetBoardStatus(storeCtx, b.ID, postgresql.BoardOpen); err != nil {
		if errors.Is(err, postgresql.ErrBoardNotFound) {
			writeUIBoardError(w, http.StatusConflict, "board is closed")
			return
		}
		slog.Error("resuming board", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to resume board")
		return
	}

	woken := 0
	if req.WakeUnread && s.boards.Wake != nil {
		woken = s.wakeUnreadMembersOnResume(storeCtx, r.Context(), store, b)
	}

	summary := fmt.Sprintf("resumed board %s (wakeUnread=%t, woken=%d)", b.ID, req.WakeUnread, woken)
	s.recordAudit(w, r, auditEventFor(postgresql.AuditBoardResume, kindBoard, b.Namespace, b.ID, "", summary))
	writeBoardJSON(w, http.StatusOK, map[string]any{"boardId": b.ID, "status": postgresql.BoardOpen, "woken": woken})
}

func (s *UIServer) wakeUnreadMembersOnResume(storeCtx, reqCtx context.Context, store uiBoardStore, b *postgresql.Board) int {
	members, err := store.ListBoardMembers(storeCtx, b.ID)
	if err != nil {
		return 0
	}
	actor := actorOf(reqCtx)
	woken := 0
	for _, m := range members {
		unread, err := store.ListReadableMessages(storeCtx, b.ID, agentBase(m.Namespace, m.AgentName), m.LastReadSeq, 100)
		if err != nil || len(unread) == 0 {
			continue
		}
		latest := unread[len(unread)-1]
		s.boards.Wake.MessagePosted(storeCtx, boards.MessageEvent{
			TenantID:   b.TenantID,
			BoardID:    b.ID,
			Seq:        latest.Seq,
			MsgID:      latest.MsgID,
			Sender:     actor,
			SenderType: boardcrypto.SenderHuman,
			To:         []string{m.Namespace + "/" + m.AgentName},
			Wake:       true,
			IsNarrowed: latest.IsNarrowed,
		})
		woken++
	}
	return woken
}

// ---- Endpoint 8: POST /api/boards/{ns}/{id}/close (RoleRunner) ----

func (s *UIServer) handleUICloseBoard(w http.ResponseWriter, r *http.Request, ns, boardID string) {
	if !requireRole(w, r, tenancy.RoleRunner) {
		return
	}
	store, ok := s.requireBoardsReady(w, false)
	if !ok {
		return
	}
	b, storeCtx, ok := s.loadUIBoard(w, r, store, ns, boardID)
	if !ok {
		return
	}
	if b.Status == postgresql.BoardClosed {
		writeUIBoardError(w, http.StatusConflict, "board is closed")
		return
	}
	if err := store.SetBoardStatus(storeCtx, b.ID, postgresql.BoardClosed); err != nil {
		if errors.Is(err, postgresql.ErrBoardNotFound) {
			writeUIBoardError(w, http.StatusConflict, "board is closed")
			return
		}
		slog.Error("closing board", "board", b.ID, "err", err)
		writeUIBoardError(w, http.StatusInternalServerError, "failed to close board")
		return
	}
	if s.boards.Wake != nil {
		s.boards.Wake.BoardClosed(storeCtx, b.TenantID, b.ID)
	}
	s.recordAudit(w, r, auditEventFor(postgresql.AuditBoardClose, kindBoard, b.Namespace, b.ID, "", fmt.Sprintf("closed board %s", b.ID)))
	writeBoardJSON(w, http.StatusOK, map[string]any{"boardId": b.ID, "status": postgresql.BoardClosed})
}
