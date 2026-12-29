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

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/boardcrypto"
	"github.com/heddles/agent-orca/internal/boards"
	"github.com/heddles/agent-orca/internal/connections"
	"github.com/heddles/agent-orca/internal/postgresql"
	"github.com/heddles/agent-orca/internal/tenancy"
)

const uiBoardRunnerUser = "board-operator"

// uiMemBoardStore extends memBoardStore with ListBoards and wake methods so
// Stage 6 UI tests exercise real crypto + real WakeDispatcher in memory.
type uiMemBoardStore struct {
	*memBoardStore
	wakes map[string][]postgresql.BoardWake
}

func newUIMemBoardStore() *uiMemBoardStore {
	return &uiMemBoardStore{
		memBoardStore: newMemBoardStore(),
		wakes:         map[string][]postgresql.BoardWake{},
	}
}

var (
	_ uiBoardStore     = (*uiMemBoardStore)(nil)
	_ boards.WakeStore = (*uiMemBoardStore)(nil)
)

// MissedWake reports nothing: redelivery is covered by the wake engine's own
// tests and the Postgres integration test.
func (m *uiMemBoardStore) MissedWake(context.Context, string) (*postgresql.MissedWake, error) {
	return nil, nil
}

func (m *uiMemBoardStore) ListBoards(_ context.Context, f postgresql.BoardFilter) ([]postgresql.Board, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []postgresql.Board
	for _, b := range m.boards {
		if f.TenantID != "" && b.TenantID != f.TenantID {
			continue
		}
		if len(f.Namespaces) > 0 && !slices.Contains(f.Namespaces, b.Namespace) {
			continue
		}
		if f.Namespace != "" && b.Namespace != f.Namespace {
			continue
		}
		if f.Status != "" && b.Status != f.Status {
			continue
		}
		if f.RootRunID != "" && b.RootRunID != f.RootRunID {
			continue
		}
		if f.WorkflowName != "" && b.WorkflowName != f.WorkflowName {
			continue
		}
		out = append(out, *b)
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *uiMemBoardStore) AddBoardMember(_ context.Context, boardID string, mem postgresql.BoardMember) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.boards[boardID]
	if !ok {
		return postgresql.ErrBoardNotFound
	}
	if b.Status == postgresql.BoardClosed {
		return postgresql.ErrBoardClosed
	}
	mem.BoardID = boardID
	mem.TenantID = b.TenantID
	mem.JoinedAt = time.Now().UTC()
	m.members[boardID] = append(m.members[boardID], mem)
	return nil
}

func (m *uiMemBoardStore) UpdateMemberState(_ context.Context, boardID, namespace, agent, sandboxName, lastRunID, harnessSession string, lastReadSeq int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.members[boardID] {
		mem := &m.members[boardID][i]
		if mem.Namespace == namespace && mem.AgentName == agent {
			if sandboxName != "" {
				mem.SandboxName = sandboxName
			}
			if lastRunID != "" {
				mem.LastRunID = lastRunID
			}
			if harnessSession != "" {
				mem.LastHarnessSessionID = harnessSession
			}
			if lastReadSeq > mem.LastReadSeq {
				mem.LastReadSeq = lastReadSeq
			}
			return nil
		}
	}
	return postgresql.ErrNotBoardMember
}

func (m *uiMemBoardStore) AddBoardSpend(_ context.Context, boardID string, deltaUSD float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.boards[boardID]; ok {
		b.SpentUSD += deltaUSD
	}
	return nil
}

func (m *uiMemBoardStore) ReserveWake(_ context.Context, r postgresql.WakeRequest) (*postgresql.BoardWake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.boards[r.BoardID]
	if !ok {
		return nil, postgresql.ErrBoardNotFound
	}
	var mem *postgresql.BoardMember
	for i := range m.members[r.BoardID] {
		if m.members[r.BoardID][i].Namespace == r.Namespace && m.members[r.BoardID][i].AgentName == r.AgentName {
			mem = &m.members[r.BoardID][i]
			break
		}
	}
	now := time.Now().UTC()
	status, reason := postgresql.WakePending, ""
	switch {
	case mem == nil:
		status, reason = postgresql.WakeBlocked, "not a board member"
	case b.Status != postgresql.BoardOpen:
		status, reason = postgresql.WakeBlocked, "board is "+b.Status
	case b.WakeCount >= b.MaxWakes:
		status, reason = postgresql.WakeBlocked, "maxWakesPerBoard reached"
	case mem.ActiveWakeRunID != "":
		status, reason = postgresql.WakeCoalesced, "wake already in flight"
	}
	w := postgresql.BoardWake{
		ID: r.WakeID, TenantID: b.TenantID, BoardID: r.BoardID, Namespace: r.Namespace,
		AgentName: r.AgentName, TriggerMsgID: r.TriggerMsgID, Status: status, Reason: reason, CreatedAt: now,
	}
	if status == postgresql.WakePending {
		b.WakeCount++
		mem.ActiveWakeRunID = "wake:" + r.WakeID
	} else {
		w.CompletedAt = &now
	}
	m.wakes[r.BoardID] = append([]postgresql.BoardWake{w}, m.wakes[r.BoardID]...)
	cp := w
	return &cp, nil
}

func (m *uiMemBoardStore) AttachWakeRun(_ context.Context, wakeID, runID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for boardID, list := range m.wakes {
		for i := range list {
			if list[i].ID == wakeID && list[i].Status == postgresql.WakePending {
				list[i].RunID = runID
				list[i].Status = postgresql.WakeRunning
				for j := range m.members[boardID] {
					if m.members[boardID][j].Namespace == list[i].Namespace && m.members[boardID][j].AgentName == list[i].AgentName {
						m.members[boardID][j].ActiveWakeRunID = runID
						m.members[boardID][j].LastRunID = runID
					}
				}
				return nil
			}
		}
	}
	return postgresql.ErrBoardNotFound
}

func (m *uiMemBoardStore) CompleteWake(_ context.Context, wakeID, status, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for boardID, list := range m.wakes {
		for i := range list {
			if list[i].ID == wakeID && (list[i].Status == postgresql.WakePending || list[i].Status == postgresql.WakeRunning) {
				list[i].Status = status
				list[i].Reason = reason
				list[i].CompletedAt = &now
				for j := range m.members[boardID] {
					if m.members[boardID][j].Namespace == list[i].Namespace && m.members[boardID][j].AgentName == list[i].AgentName {
						m.members[boardID][j].ActiveWakeRunID = ""
					}
				}
				return nil
			}
		}
	}
	return postgresql.ErrBoardNotFound
}

func (m *uiMemBoardStore) ListBoardWakes(_ context.Context, boardID string, limit int) ([]postgresql.BoardWake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]postgresql.BoardWake(nil), m.wakes[boardID]...)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *uiMemBoardStore) ListActiveBoardWakes(_ context.Context, boardID string) ([]postgresql.BoardWake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []postgresql.BoardWake
	for _, w := range m.wakes[boardID] {
		if w.Status == fleetPendingStatus || w.Status == "running" {
			out = append(out, w)
		}
	}
	return out, nil
}

// ---- test fixture ----

type uiBoardFixture struct {
	t        *testing.T
	ui       *UIServer
	store    *uiMemBoardStore
	audit    *fakeAudit
	crd      client.Client
	rt       *BoardsRuntime
	boardID  string
	tenantID string
	ns       string
	viewer   *TenantIdentity
	runner   *TenantIdentity
	other    *TenantIdentity
}

func newUIBoardFixture(t *testing.T) *uiBoardFixture {
	t.Helper()
	store := newUIMemBoardStore()
	kek := make([]byte, 32)
	if _, err := rand.Read(kek); err != nil {
		t.Fatal(err)
	}
	kr, err := connections.NewKeyring("k1", map[string][]byte{"k1": kek})
	if err != nil {
		t.Fatal(err)
	}
	prov, err := boards.NewProvisioner(kr, store)
	if err != nil {
		t.Fatal(err)
	}
	ctx := postgresql.WithPlatform(context.Background())
	ca, err := prov.EnsureCA(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gw, err := boards.NewHumanGateway(ca)
	if err != nil {
		t.Fatal(err)
	}
	notifier := boards.NewMemNotifier()

	tenantID := "tnt_alpha"
	ns := boardTestNS
	const (
		boardAgentAlice = "alice"
		boardAgentBob   = "worker-b"
	)
	tc := &agentorcav1alpha1.TenantConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha", Labels: map[string]string{tenancy.LabelTenantID: tenantID}},
		Spec: agentorcav1alpha1.TenantConfigSpec{
			AllowedNamespaces: []string{ns},
			Boards:            &agentorcav1alpha1.TenantBoardsSpec{DefaultPolicy: agentorcav1alpha1.BoardPolicyTenant},
		},
	}
	alice := &agentorcav1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: boardAgentAlice, Namespace: ns, Labels: map[string]string{tenancy.LabelTenantID: tenantID}},
		Spec:       agentorcav1alpha1.AgentSpec{Boards: &agentorcav1alpha1.AgentBoardsSpec{Policy: agentorcav1alpha1.BoardPolicyTenant}},
	}
	bob := &agentorcav1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: boardAgentBob, Namespace: ns, Labels: map[string]string{tenancy.LabelTenantID: tenantID}},
		Spec:       agentorcav1alpha1.AgentSpec{Boards: &agentorcav1alpha1.AgentBoardsSpec{Policy: agentorcav1alpha1.BoardPolicyTenant}},
	}
	crd := fake.NewClientBuilder().WithScheme(adminScheme(t)).WithObjects(tc, alice, bob).Build()

	wake := &boards.WakeDispatcher{
		Store:  store,
		Client: crd,
		Async:  false,
	}
	rt := &BoardsRuntime{
		Provisioner:  prov,
		CA:           ca,
		HumanGateway: gw,
		Notifier:     notifier,
		Wake:         wake,
	}

	b, err := store.CreateBoard(postgresql.WithTenant(context.Background(), tenantID), postgresql.Board{
		ID:            "brd-1",
		TenantID:      tenantID,
		Namespace:     ns,
		Topic:         "Investigate checkout latency",
		Kind:          boardKindTask,
		RootRunID:     "run-root-1",
		WorkflowName:  "wf-incident",
		CreatedByType: boardcrypto.SenderAgent,
		CreatedByID:   ns + "/" + boardAgentAlice,
		Status:        postgresql.BoardOpen,
		MaxWakes:      10,
	}, []postgresql.BoardMember{
		{Namespace: ns, AgentName: boardAgentAlice, Role: boardRoleReadWrite, AddedBy: ns + "/" + boardAgentAlice},
		{Namespace: ns, AgentName: boardAgentBob, Role: boardRoleReadWrite, AddedBy: ns + "/" + boardAgentAlice},
	})
	if err != nil {
		t.Fatal(err)
	}

	audit := &fakeAudit{}
	ui := &UIServer{
		crdClient:  crd,
		boards:     rt,
		boardStore: store,
		audit:      audit,
	}
	return &uiBoardFixture{
		t:        t,
		ui:       ui,
		store:    store,
		audit:    audit,
		crd:      crd,
		rt:       rt,
		boardID:  b.ID,
		tenantID: tenantID,
		ns:       ns,
		viewer:   &TenantIdentity{TenantID: tenantID, TenantName: "alpha", Namespaces: []string{ns}, Roles: tenancy.RoleViewer.Expand(), UserID: "vic"},
		runner:   &TenantIdentity{TenantID: tenantID, TenantName: "alpha", Namespaces: []string{ns}, Roles: tenancy.RoleRunner.Expand(), UserID: uiBoardRunnerUser},
		other:    &TenantIdentity{TenantID: "tnt_beta", TenantName: "beta", Namespaces: []string{"team-b"}, Roles: tenancy.RoleAdmin.Expand(), UserID: "eve"},
	}
}

func (f *uiBoardFixture) do(id *TenantIdentity, method, target, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if id != nil {
		r = r.WithContext(tenantCtx(id))
	}
	rec := httptest.NewRecorder()
	f.ui.Handler().ServeHTTP(rec, r)
	return rec
}

// seedAgentMessage encrypts & signs a real message as agentName and stores it.
func (f *uiBoardFixture) seedAgentMessage(agentName, runID, msgID, plaintext string, artifacts []boardcrypto.ArtifactRef) int64 {
	f.t.Helper()
	ctx := postgresql.WithTenant(context.Background(), f.tenantID)
	aliceKEM, err := f.rt.Provisioner.EnsureAgentKEMKey(ctx, f.rt.CA, f.tenantID, f.ns, "alice", agentorcav1alpha1.BoardKEMHybrid)
	if err != nil {
		f.t.Fatal(err)
	}
	bobKEM, err := f.rt.Provisioner.EnsureAgentKEMKey(ctx, f.rt.CA, f.tenantID, f.ns, "worker-b", agentorcav1alpha1.BoardKEMHybrid)
	if err != nil {
		f.t.Fatal(err)
	}
	auditCert, err := f.rt.Provisioner.EnsureTenantAuditKey(ctx, f.rt.CA, f.tenantID, agentorcav1alpha1.BoardKEMHybrid)
	if err != nil {
		f.t.Fatal(err)
	}
	signKey, err := boardcrypto.GenerateSigningKey()
	if err != nil {
		f.t.Fatal(err)
	}
	now := time.Now().UTC()
	senderCert, err := boards.IssueAgentCert(f.rt.CA, now, time.Hour, f.tenantID, f.ns, agentName, runID, signKey.PublicKey())
	if err != nil {
		f.t.Fatal(err)
	}
	env, err := boardcrypto.Seal(boardcrypto.SealParams{
		Header: boardcrypto.CanonicalHeader{
			Kind:       boardcrypto.KindMessage,
			TenantID:   f.tenantID,
			BoardID:    f.boardID,
			MsgID:      msgID,
			SenderType: boardcrypto.SenderAgent,
			SenderID:   f.ns + "/" + agentName,
			SenderRun:  runID,
			SenderSeq:  1,
			Artifacts:  artifacts,
			Timestamp:  now,
		},
		Plaintext:  []byte(plaintext),
		Recipients: []*boardcrypto.BoardIdentityCert{aliceKEM, bobKEM, auditCert},
		SenderCert: senderCert,
		SenderKey:  signKey,
		CAPub:      f.rt.CA.PublicKey(),
		Now:        now,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	keys, err := toStoredWrappedKeys(env.WrappedKeys)
	if err != nil {
		f.t.Fatal(err)
	}
	hdr, _ := env.Header()
	seq, err := f.store.AppendBoardMessage(ctx, f.boardID, postgresql.BoardMessage{
		BoardID:         f.boardID,
		MsgID:           msgID,
		TenantID:        f.tenantID,
		SenderType:      hdr.SenderType,
		SenderID:        hdr.SenderID,
		SenderRunID:     hdr.SenderRun,
		RecipientsHash:  hdr.RecipientsHash,
		IsNarrowed:      hdr.IsNarrowed,
		CanonicalHeader: env.HeaderBytes,
		Ciphertext:      env.Ciphertext,
		Signature:       env.Signature,
		SenderCert:      env.SenderCert.Encode(),
	}, keys)
	if err != nil {
		f.t.Fatal(err)
	}
	return seq
}

func (f *uiBoardFixture) seedArtifact(name string, version int32, contentType string, raw []byte) string {
	f.t.Helper()
	const (
		agentName = "alice"
		runID     = "run-alice-1"
	)
	ctx := postgresql.WithTenant(context.Background(), f.tenantID)
	aliceKEM, err := f.rt.Provisioner.EnsureAgentKEMKey(ctx, f.rt.CA, f.tenantID, f.ns, "alice", agentorcav1alpha1.BoardKEMHybrid)
	if err != nil {
		f.t.Fatal(err)
	}
	auditCert, err := f.rt.Provisioner.EnsureTenantAuditKey(ctx, f.rt.CA, f.tenantID, agentorcav1alpha1.BoardKEMHybrid)
	if err != nil {
		f.t.Fatal(err)
	}
	signKey, err := boardcrypto.GenerateSigningKey()
	if err != nil {
		f.t.Fatal(err)
	}
	now := time.Now().UTC()
	senderCert, err := boards.IssueAgentCert(f.rt.CA, now, time.Hour, f.tenantID, f.ns, agentName, runID, signKey.PublicKey())
	if err != nil {
		f.t.Fatal(err)
	}
	sum := sha512.Sum384(raw)
	shaHex := hex.EncodeToString(sum[:])
	env, err := boardcrypto.Seal(boardcrypto.SealParams{
		Header: boardcrypto.CanonicalHeader{
			Kind:            boardcrypto.KindArtifact,
			TenantID:        f.tenantID,
			BoardID:         f.boardID,
			SenderType:      boardcrypto.SenderAgent,
			SenderID:        f.ns + "/" + agentName,
			SenderRun:       runID,
			ArtifactName:    name,
			ArtifactVersion: version,
			ContentType:     contentType,
			SizeBytes:       int64(len(raw)),
			Timestamp:       now,
		},
		Plaintext:  raw,
		Recipients: []*boardcrypto.BoardIdentityCert{aliceKEM, auditCert},
		SenderCert: senderCert,
		SenderKey:  signKey,
		CAPub:      f.rt.CA.PublicKey(),
		Now:        now,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	keys, err := toStoredWrappedKeys(env.WrappedKeys)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.PutBoardArtifact(ctx, postgresql.BoardArtifact{
		BoardID:         f.boardID,
		Name:            name,
		Version:         version,
		TenantID:        f.tenantID,
		ContentType:     contentType,
		SizeBytes:       int64(len(raw)),
		PlaintextSHA384: shaHex,
		CanonicalHeader: env.HeaderBytes,
		Ciphertext:      env.Ciphertext,
		Signature:       env.Signature,
		SenderCert:      env.SenderCert.Encode(),
	}, keys); err != nil {
		f.t.Fatal(err)
	}
	return shaHex
}

func TestUIBoards_503WhenDisabled(t *testing.T) {
	s := &UIServer{}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/boards"},
		{http.MethodGet, "/api/boards/team-a/brd-1"},
		{http.MethodGet, "/api/boards/team-a/brd-1/stream"},
		{http.MethodGet, "/api/boards/team-a/brd-1/artifacts/report.md"},
		{http.MethodPost, "/api/boards/team-a/brd-1/messages"},
		{http.MethodPost, "/api/boards/team-a/brd-1/pause"},
		{http.MethodPost, "/api/boards/team-a/brd-1/resume"},
		{http.MethodPost, "/api/boards/team-a/brd-1/close"},
	} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
}

func TestUIBoards_RBACAndTenantIsolation(t *testing.T) {
	f := newUIBoardFixture(t)
	f.seedAgentMessage("alice", "run-alice-1", "msg-1", "hello team", nil)
	f.seedArtifact("plan.md", 1, "text/markdown", []byte("# Plan"))

	// RoleViewer can read list, detail, and artifact.
	if rec := f.do(f.viewer, http.MethodGet, "/api/boards", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer list = %d: %s", rec.Code, rec.Body)
	}
	if rec := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer get = %d: %s", rec.Code, rec.Body)
	}
	if rec := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1/artifacts/plan.md", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer artifact = %d: %s", rec.Code, rec.Body)
	}

	// RoleViewer gets 403 on write/lifecycle endpoints.
	for _, tc := range []struct{ path, body string }{
		{"/api/boards/team-a/brd-1/messages", `{"body":"steer"}`},
		{"/api/boards/team-a/brd-1/pause", `{}`},
		{"/api/boards/team-a/brd-1/resume", `{}`},
		{"/api/boards/team-a/brd-1/close", `{}`},
	} {
		if rec := f.do(f.viewer, http.MethodPost, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Errorf("viewer POST %s = %d, want 403", tc.path, rec.Code)
		}
	}
	if len(f.audit.events) != 0 {
		t.Errorf("viewer denials must not write audit rows, got %+v", f.audit.events)
	}

	// Cross-tenant admin gets 404 on every board route and disallowed namespace filter.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/boards?namespace=team-a", ""},
		{http.MethodGet, "/api/boards/team-a/brd-1", ""},
		{http.MethodGet, "/api/boards/team-a/brd-1/stream", ""},
		{http.MethodGet, "/api/boards/team-a/brd-1/artifacts/plan.md", ""},
		{http.MethodPost, "/api/boards/team-a/brd-1/messages", `{"body":"nope"}`},
		{http.MethodPost, "/api/boards/team-a/brd-1/pause", `{}`},
		{http.MethodPost, "/api/boards/team-a/brd-1/resume", `{}`},
		{http.MethodPost, "/api/boards/team-a/brd-1/close", `{}`},
	} {
		if rec := f.do(f.other, tc.method, tc.path, tc.body); rec.Code != http.StatusNotFound {
			t.Errorf("other tenant %s %s = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}

	// Cross-tenant list without namespace filter returns empty list (never leaks brd-1).
	rec := f.do(f.other, http.MethodGet, "/api/boards", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("other tenant list = %d", rec.Code)
	}
	var listed struct {
		Boards []uiBoardSummary `json:"boards"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Boards) != 0 {
		t.Errorf("other tenant saw %d boards, want 0", len(listed.Boards))
	}

	// Same-tenant wrong namespace in URL path gets 404.
	if rec := f.do(f.viewer, http.MethodGet, "/api/boards/wrong-ns/brd-1", ""); rec.Code != http.StatusNotFound {
		t.Errorf("wrong namespace = %d, want 404", rec.Code)
	}
}

func TestUIBoards_AuditDecryptionAndTamperDetection(t *testing.T) {
	f := newUIBoardFixture(t)
	sha := f.seedArtifact("report.md", 1, "text/markdown", []byte("# Findings"))
	f.seedAgentMessage("alice", "run-alice-1", "msg-good", "Latency spike traced to pool exhaustion", []boardcrypto.ArtifactRef{
		{Name: "report.md", Version: 1, ContentType: "text/markdown", SHA384: sha, SizeBytes: 10},
	})
	f.seedAgentMessage("worker-b", "run-bob-2", "msg-tampered", "Original worker-b text", nil)

	// Add an invite re-wrap key row to msg-good to ensure audit verification
	// filters to originally signed keys and still succeeds.
	f.store.mu.Lock()
	f.store.msgKeys[f.boardID]["msg-good"] = append(f.store.msgKeys[f.boardID]["msg-good"], postgresql.BoardWrappedKey{
		RecipientID: "agent:team-a/charlie", KEMID: 1, KeyVersion: 1, WrappedDEK: []byte("extra-rewrap"),
	})
	// Tamper with msg-tampered's ciphertext in storage.
	for i := range f.store.messages[f.boardID] {
		if f.store.messages[f.boardID][i].MsgID == "msg-tampered" {
			f.store.messages[f.boardID][i].Ciphertext[0] ^= 0xff
		}
	}
	f.store.mu.Unlock()

	rec := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET board = %d: %s", rec.Code, rec.Body)
	}
	var detail uiBoardDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Board.ID != f.boardID || detail.Board.MemberCount != 2 {
		t.Fatalf("board = %+v", detail.Board)
	}
	if len(detail.Members) != 2 || len(detail.Artifacts) != 1 || len(detail.Messages) != 2 {
		t.Fatalf("counts: members=%d artifacts=%d messages=%d", len(detail.Members), len(detail.Artifacts), len(detail.Messages))
	}

	good := detail.Messages[0]
	if !good.Verified || good.VerifyError != "" || good.SignatureAlg != "ml-dsa-87" {
		t.Errorf("good msg verification = %+v", good)
	}
	if good.Body != "Latency spike traced to pool exhaustion" || good.SenderType != "agent" || good.SenderID != "team-a/alice" || good.SenderRunID != "run-alice-1" {
		t.Errorf("good msg fields = %+v", good)
	}
	if !strings.Contains(good.ProvenanceLabel, "team-a/alice") || len(good.Artifacts) != 1 || len(good.Recipients) != 2 {
		t.Errorf("good msg provenance/artifacts/recipients = %+v", good)
	}

	bad := detail.Messages[1]
	if bad.Verified || bad.VerifyError == "" || bad.Body != "" || bad.SignatureAlg != "ml-dsa-87" {
		t.Errorf("tampered msg must report verified=false, verifyError, and empty body; got %+v", bad)
	}

	// Ensure Tenant Audit private key bytes never appear in the HTTP response.
	priv, _, err := f.rt.Provisioner.OpenTenantAuditKey(postgresql.WithTenant(context.Background(), f.tenantID), f.tenantID, 0)
	if err != nil {
		t.Fatal(err)
	}
	privBytes, err := priv.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(privBytes)
	if bytes.Contains(rec.Body.Bytes(), privBytes) || strings.Contains(rec.Body.String(), base64.StdEncoding.EncodeToString(privBytes)) {
		t.Fatal("SECURITY VIOLATION: tenant audit private key appeared in HTTP response")
	}
}

func (f *uiBoardFixture) assertAgentCanDecryptHumanPost(ctx context.Context, agentName, wantSender, wantBody string) {
	f.t.Helper()
	msgs, err := f.store.ListReadableMessages(ctx, f.boardID, "agent:"+f.ns+"/"+agentName, 0, 10)
	if err != nil || len(msgs) != 1 {
		f.t.Fatalf("%s readable msgs = %d, err = %v", agentName, len(msgs), err)
	}
	key, _, err := f.rt.Provisioner.OpenAgentKEMKey(ctx, f.tenantID, f.ns, agentName, msgs[0].Key.KeyVersion)
	if err != nil {
		f.t.Fatal(err)
	}
	allKeys, err := f.store.MessageKeys(ctx, f.boardID, []string{msgs[0].MsgID})
	if err != nil {
		f.t.Fatal(err)
	}
	env, err := buildSignedEnvelope(msgs[0].CanonicalHeader, msgs[0].Ciphertext, msgs[0].Signature, msgs[0].SenderCert, allKeys[msgs[0].MsgID])
	if err != nil {
		f.t.Fatal(err)
	}
	pt, hdr, err := boardcrypto.Open(env, boardcrypto.OpenParams{
		CAPub:    f.rt.CA.PublicKey(),
		TenantID: f.tenantID,
		BoardID:  f.boardID,
		SelfID:   boardcrypto.AgentRecipientID(f.ns, agentName, msgs[0].Key.KeyVersion),
		SelfKey:  key,
	})
	if err != nil {
		f.t.Fatalf("%s Open() failed: %v", agentName, err)
	}
	if string(pt) != wantBody || hdr.SenderType != boardcrypto.SenderHuman || hdr.SenderID != wantSender {
		f.t.Errorf("%s decrypted (%q, %s, %s)", agentName, string(pt), hdr.SenderType, hdr.SenderID)
	}
}

func TestUIBoards_HumanSteeringSignDecryptWakeAndAudit(t *testing.T) {
	f := newUIBoardFixture(t)
	secretSteering := "Rotate the checkout-db password secret-xyz-987 immediately"

	// Attempt to spoof senderId/senderType in the request payload — must be ignored.
	payload := `{"body":"` + secretSteering + `","to":["worker-b"],"senderId":"spoofed-user","senderType":"agent"}`
	rec := f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/messages", payload)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST human message = %d: %s", rec.Code, rec.Body)
	}
	var posted uiBoardMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &posted); err != nil {
		t.Fatal(err)
	}
	if posted.SenderType != boardcrypto.SenderHuman || posted.SenderID != uiBoardRunnerUser || !posted.Verified || !posted.IsNarrowed {
		t.Fatalf("posted = %+v", posted)
	}
	if !slices.Equal(posted.Recipients, []string{"team-a/worker-b"}) {
		t.Errorf("recipients = %v, want [team-a/worker-b]", posted.Recipients)
	}

	// Target agent (worker-b) MUST decrypt/verify; excluded agent (alice) MUST have 0 readable messages.
	ctx := postgresql.WithTenant(context.Background(), f.tenantID)
	f.assertAgentCanDecryptHumanPost(ctx, "worker-b", uiBoardRunnerUser, secretSteering)
	aliceMsgs, err := f.store.ListReadableMessages(ctx, f.boardID, "agent:team-a/alice", 0, 10)
	if err != nil || len(aliceMsgs) != 0 {
		t.Fatalf("alice readable msgs = %d, want 0 (narrowed to worker-b)", len(aliceMsgs))
	}

	// Verify WakeDispatcher ran for worker-b (default wake=true) and created an AgentRun.
	wakes, err := f.store.ListBoardWakes(ctx, f.boardID, 10)
	if err != nil || len(wakes) != 1 || wakes[0].AgentName != "worker-b" || wakes[0].Status != postgresql.WakeRunning {
		t.Fatalf("wakes = %+v, err = %v", wakes, err)
	}
	var runs agentorcav1alpha1.AgentRunList
	if err := f.crd.List(context.Background(), &runs); err != nil || len(runs.Items) != 1 {
		t.Fatalf("created wake runs = %d, err = %v", len(runs.Items), err)
	}

	// Verify AuditBoardPost row exists and NEVER contains plaintext secrets.
	ev := requireOneAudit(t, f.audit, postgresql.AuditBoardPost, kindBoard, f.ns, f.boardID, uiBoardRunnerUser, secretSteering, "secret-xyz-987", "checkout-db")
	if !strings.Contains(ev.Summary, posted.MsgID) || !strings.Contains(ev.Summary, "bytes") || !strings.Contains(ev.Summary, "1 recipients") {
		t.Errorf("audit summary = %q, want msgId, bytes, recipient count", ev.Summary)
	}

	// Posting with wake=false must not create a new wake.
	f.audit.events = nil
	rec2 := f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/messages", `{"body":"FYI no wake","wake":false}`)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("POST wake=false = %d: %s", rec2.Code, rec2.Body)
	}
	wakesAfter, _ := f.store.ListBoardWakes(ctx, f.boardID, 10)
	if len(wakesAfter) != 1 {
		t.Errorf("wakes count = %d, want 1 (wake=false should not wake)", len(wakesAfter))
	}

	// Unknown recipient rejected with 400.
	if rec3 := f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/messages", `{"body":"hi","to":["team-a/charlie"]}`); rec3.Code != http.StatusBadRequest {
		t.Errorf("unknown recipient = %d, want 400", rec3.Code)
	}
}

func TestUIBoards_SSEStreamLiveDelivery(t *testing.T) {
	f := newUIBoardFixture(t)
	f.seedAgentMessage("alice", "run-alice-1", "msg-1", "first msg", nil)
	f.seedAgentMessage("worker-b", "run-bob-2", "msg-2", "second catchup msg", nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), tenantIdentityKey, f.viewer)
		f.ui.Handler().ServeHTTP(w, r.WithContext(ctx))
	}))
	defer srv.Close()

	streamCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, srv.URL+"/api/boards/team-a/brd-1/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", "1")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	msgCh := make(chan uiBoardMessage, 4)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var m uiBoardMessage
				if json.Unmarshal([]byte(data), &m) == nil {
					msgCh <- m
				}
			}
		}
	}()

	// Expect catch-up seq 2 (since Last-Event-ID=1 skipped seq 1).
	select {
	case m := <-msgCh:
		if m.Seq != 2 || m.Body != "second catchup msg" || !m.Verified {
			t.Fatalf("catchup msg = %+v", m)
		}
	case <-streamCtx.Done():
		t.Fatal("timed out waiting for catch-up SSE message")
	}

	// Post a live human steering message and assert immediate SSE delivery.
	rec := f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/messages", `{"body":"live steering update","wake":false}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("live post = %d: %s", rec.Code, rec.Body)
	}

	select {
	case m := <-msgCh:
		if m.Seq != 3 || m.Body != "live steering update" || m.SenderType != boardcrypto.SenderHuman || !m.Verified {
			t.Fatalf("live msg = %+v", m)
		}
	case <-streamCtx.Done():
		t.Fatal("timed out waiting for live SSE message")
	}
}

func TestUIBoards_ArtifactDecryptionVersionsAndTamper(t *testing.T) {
	f := newUIBoardFixture(t)
	sha1 := f.seedArtifact("diff.patch", 1, "text/x-diff", []byte("--- a\n+++ b\n+v1"))
	sha2 := f.seedArtifact("diff.patch", 2, "text/x-diff", []byte("--- a\n+++ b\n+v2"))
	binData := []byte{0xff, 0xfe, 0x00, 0x01, 0x80}
	f.seedArtifact("dump.bin", 1, "application/octet-stream", binData)

	// Default (no ?version=) returns latest (v2).
	rec := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1/artifacts/diff.patch", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET artifact latest = %d: %s", rec.Code, rec.Body)
	}
	var a2 uiDecryptedArtifact
	if err := json.Unmarshal(rec.Body.Bytes(), &a2); err != nil {
		t.Fatal(err)
	}
	if a2.Version != 2 || !a2.Verified || a2.PlaintextSHA384 != sha2 || a2.Content != "--- a\n+++ b\n+v2" || a2.Encoding != "utf-8" {
		t.Errorf("artifact v2 = %+v", a2)
	}

	// Explicit ?version=1 returns v1.
	rec1 := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1/artifacts/diff.patch?version=1", "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET artifact v1 = %d", rec1.Code)
	}
	var a1 uiDecryptedArtifact
	if err := json.Unmarshal(rec1.Body.Bytes(), &a1); err != nil {
		t.Fatal(err)
	}
	if a1.Version != 1 || !a1.Verified || a1.PlaintextSHA384 != sha1 || a1.Content != "--- a\n+++ b\n+v1" {
		t.Errorf("artifact v1 = %+v", a1)
	}

	// Binary artifact uses base64 encoding.
	recBin := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1/artifacts/dump.bin", "")
	if recBin.Code != http.StatusOK {
		t.Fatalf("GET binary artifact = %d", recBin.Code)
	}
	var ab uiDecryptedArtifact
	if err := json.Unmarshal(recBin.Body.Bytes(), &ab); err != nil {
		t.Fatal(err)
	}
	if !ab.Verified || ab.Encoding != "base64" || ab.Content != base64.StdEncoding.EncodeToString(binData) {
		t.Errorf("binary artifact = %+v", ab)
	}

	// Tampered artifact returns verified=false and empty content.
	f.store.mu.Lock()
	for i := range f.store.artifacts[f.boardID] {
		if f.store.artifacts[f.boardID][i].Name == "diff.patch" && f.store.artifacts[f.boardID][i].Version == 2 {
			f.store.artifacts[f.boardID][i].Ciphertext[0] ^= 0xff
		}
	}
	f.store.mu.Unlock()
	recBad := f.do(f.viewer, http.MethodGet, "/api/boards/team-a/brd-1/artifacts/diff.patch?version=2", "")
	if recBad.Code != http.StatusOK {
		t.Fatalf("GET tampered artifact = %d", recBad.Code)
	}
	var aBad uiDecryptedArtifact
	if err := json.Unmarshal(recBad.Body.Bytes(), &aBad); err != nil {
		t.Fatal(err)
	}
	if aBad.Verified || aBad.VerifyError == "" || aBad.Content != "" {
		t.Errorf("tampered artifact = %+v", aBad)
	}
}

func TestUIBoards_PauseResumeCloseLifecycle(t *testing.T) {
	f := newUIBoardFixture(t)
	f.seedAgentMessage("alice", "run-alice-1", "msg-unread", "please check this", nil)

	// Pause
	rec := f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/pause", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("pause = %d: %s", rec.Code, rec.Body)
	}
	requireOneAudit(t, f.audit, postgresql.AuditBoardPause, kindBoard, f.ns, f.boardID, uiBoardRunnerUser)
	f.audit.events = nil

	// Resume with wakeUnread=true wakes members with unread messages.
	rec = f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/resume", `{"wakeUnread":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	requireOneAudit(t, f.audit, postgresql.AuditBoardResume, kindBoard, f.ns, f.boardID, uiBoardRunnerUser)
	f.audit.events = nil
	wakes, _ := f.store.ListBoardWakes(postgresql.WithTenant(context.Background(), f.tenantID), f.boardID, 10)
	if len(wakes) != 2 {
		t.Errorf("resume wakeUnread wakes = %d, want 2 (alice + worker-b)", len(wakes))
	}

	// Close fails in-flight wakes and records AuditBoardClose.
	rec = f.do(f.runner, http.MethodPost, "/api/boards/team-a/brd-1/close", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("close = %d: %s", rec.Code, rec.Body)
	}
	requireOneAudit(t, f.audit, postgresql.AuditBoardClose, kindBoard, f.ns, f.boardID, uiBoardRunnerUser)
	f.audit.events = nil

	wakesAfterClose, _ := f.store.ListBoardWakes(postgresql.WithTenant(context.Background(), f.tenantID), f.boardID, 10)
	for _, w := range wakesAfterClose {
		if w.Status != postgresql.WakeFailed {
			t.Errorf("wake %s status = %q after close, want failed", w.ID, w.Status)
		}
	}

	// Closed board rejects post, pause, resume, close with 409 Conflict and writes no audit rows.
	for _, tc := range []struct{ path, body string }{
		{"/api/boards/team-a/brd-1/messages", `{"body":"after close"}`},
		{"/api/boards/team-a/brd-1/pause", `{}`},
		{"/api/boards/team-a/brd-1/resume", `{}`},
		{"/api/boards/team-a/brd-1/close", `{}`},
	} {
		if r := f.do(f.runner, http.MethodPost, tc.path, tc.body); r.Code != http.StatusConflict {
			t.Errorf("closed POST %s = %d, want 409", tc.path, r.Code)
		}
	}
	if len(f.audit.events) != 0 {
		t.Errorf("closed board 409s wrote audit events: %+v", f.audit.events)
	}
}

func TestUIBoards_ListFiltersAndTimeoutMiddleware(t *testing.T) {
	f := newUIBoardFixture(t)
	_, err := f.store.CreateBoard(postgresql.WithTenant(context.Background(), f.tenantID), postgresql.Board{
		ID: "brd-2", TenantID: f.tenantID, Namespace: f.ns, Topic: "Standing room", Kind: boardKindStanding,
		Name: "ops", Status: postgresql.BoardPaused, MaxWakes: 5,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Filter by rootRunId
	rec := f.do(f.viewer, http.MethodGet, "/api/boards?rootRunId=run-root-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list rootRunId = %d", rec.Code)
	}
	var out struct {
		Boards []uiBoardSummary `json:"boards"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Boards) != 1 || out.Boards[0].ID != "brd-1" {
		t.Errorf("rootRunId filter = %+v", out.Boards)
	}

	// Filter by workflowName
	rec = f.do(f.viewer, http.MethodGet, "/api/boards?workflowName=wf-incident", "")
	out.Boards = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Boards) != 1 || out.Boards[0].ID != "brd-1" {
		t.Errorf("workflowName filter = %+v", out.Boards)
	}

	// Filter by status=paused
	rec = f.do(f.viewer, http.MethodGet, "/api/boards?status=paused", "")
	out.Boards = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Boards) != 1 || out.Boards[0].ID != "brd-2" {
		t.Errorf("status filter = %+v", out.Boards)
	}

	// Verify uiRequestTimeoutMiddleware grants uiBoardStreamWindow to /stream and default timeout to normal paths.
	var normalRem, streamRem time.Duration
	probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		dl, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("missing request deadline")
		}
		if strings.HasSuffix(r.URL.Path, "/stream") {
			streamRem = time.Until(dl)
		} else {
			normalRem = time.Until(dl)
		}
	})
	h := uiRequestTimeoutMiddleware(probe, 2*time.Second)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/boards", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/boards/team-a/brd-1/stream", nil))
	if normalRem > 3*time.Second {
		t.Errorf("normal request deadline too long: %v", normalRem)
	}
	if streamRem < time.Minute {
		t.Errorf("board stream deadline too short: %v", streamRem)
	}
}

func TestUIBoards_OpenAPIDescribesAllEndpoints(t *testing.T) {
	raw, err := uiOpenAPIJSONBytes()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"/api/boards":                                   {"get"},
		"/api/boards/{namespace}/{id}":                  {"get"},
		"/api/boards/{namespace}/{id}/stream":           {"get"},
		"/api/boards/{namespace}/{id}/artifacts/{name}": {"get"},
		"/api/boards/{namespace}/{id}/messages":         {"post"},
		"/api/boards/{namespace}/{id}/pause":            {"post"},
		"/api/boards/{namespace}/{id}/resume":           {"post"},
		"/api/boards/{namespace}/{id}/close":            {"post"},
	}
	for path, methods := range want {
		for _, m := range methods {
			if _, ok := doc.Paths[path][m]; !ok {
				t.Errorf("openapi-ui.yaml lacks %s %s", strings.ToUpper(m), path)
			}
		}
	}
	for _, name := range []string{
		"BoardSummary", "BoardListResponse", "BoardMember", "BoardArtifactRef",
		"BoardArtifactMeta", "BoardWake", "BoardMessage", "BoardDetailResponse",
		"BoardDecryptedArtifact", "BoardHumanPostRequest", "BoardResumeRequest", "BoardStatusResponse",
	} {
		if _, ok := doc.Components.Schemas[name]; !ok {
			t.Errorf("openapi-ui.yaml schema %s is not defined", name)
		}
	}
}

func TestUIBoards_ActiveRunsSurviveManyNewerWakes(t *testing.T) {
	f := newUIBoardFixture(t)
	f.store.mu.Lock()
	f.store.members["brd-1"][0].ActiveWakeRunID = "run-long"
	wakes := make([]postgresql.BoardWake, 0, 101)
	for i := range 100 {
		wakes = append(wakes, postgresql.BoardWake{ID: fmt.Sprintf("wake-%d", i), BoardID: "brd-1", Status: "coalesced"})
	}
	f.store.wakes["brd-1"] = append(wakes, postgresql.BoardWake{ID: "wake-long", BoardID: "brd-1", RunID: "run-long", Status: "running"})
	f.store.mu.Unlock()

	rec := f.do(f.viewer, http.MethodGet, "/api/boards?rootRunId=run-root-1", "")
	var list struct {
		Boards []uiBoardSummary `json:"boards"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Boards) != 1 || list.Boards[0].ActiveRunCount != 1 {
		t.Errorf("list = %d %+v, want activeRunCount 1", rec.Code, list.Boards)
	}

	rec = f.do(f.viewer, http.MethodGet, "/api/boards/"+f.ns+"/brd-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d", rec.Code)
	}
	var detail struct {
		Board uiBoardSummary `json:"board"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Board.ActiveRunCount != 1 {
		t.Errorf("detail activeRunCount = %d, want 1", detail.Board.ActiveRunCount)
	}
	if !strings.Contains(rec.Body.String(), "run-long") || !strings.Contains(rec.Body.String(), "wake-long") {
		t.Error("detail is missing the active wake that is older than the 100 recent rows")
	}
}
