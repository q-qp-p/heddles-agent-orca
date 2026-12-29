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

package controller

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
)

func TestShouldRunIngestion(t *testing.T) {
	fresh := metav1.NewTime(time.Now().Add(-1 * time.Minute))
	stale := metav1.NewTime(time.Now().Add(-30 * time.Minute))

	mkKB := func(intervalSecs int, stamp *metav1.Time, lastHash string) *agentorcav1alpha1.KnowledgeBase {
		k := &agentorcav1alpha1.KnowledgeBase{
			ObjectMeta: metav1.ObjectMeta{Name: "cookbooks", Namespace: "test"},
			Spec: agentorcav1alpha1.KnowledgeBaseSpec{
				Ingestion: &agentorcav1alpha1.IngestionConfig{SyncIntervalSeconds: intervalSecs},
			},
		}
		if stamp != nil {
			k.Status.IngestionSyncTimes = map[string]metav1.Time{"kb-src-cookbooks": *stamp}
		}
		if lastHash != "" {
			k.Status.IngestionInputHashes = map[string]string{"kb-src-cookbooks": lastHash}
		}
		return k
	}

	tests := []struct {
		name        string
		kb          *agentorcav1alpha1.KnowledgeBase
		currentHash string
		want        bool
	}{
		{"one-shot never synced", mkKB(0, nil, ""), "h1", true},
		{"one-shot synced same hash stops", mkKB(0, &fresh, "h1"), "h1", false},
		{"one-shot synced long ago same hash stops", mkKB(0, &stale, "h1"), "h1", false},
		{"one-shot synced input changed re-runs", mkKB(0, &fresh, "h1"), "h2", true},
		{"one-shot pre-upgrade empty hash establishes baseline", mkKB(0, &fresh, ""), "h1", true},
		{"periodic fresh same hash waits", mkKB(600, &fresh, "h1"), "h1", false},
		{"periodic fresh input changed runs immediately", mkKB(600, &fresh, "h1"), "h2", true},
		{"periodic fresh pre-upgrade empty hash honors interval", mkKB(600, &fresh, ""), "h1", false},
		{"periodic stale same hash runs", mkKB(600, &stale, "h1"), "h1", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRunIngestion(tc.kb, "kb-src-cookbooks", tc.currentHash); got != tc.want {
				t.Errorf("shouldRunIngestion() = %v, want %v", got, tc.want)
			}
		})
	}
}

func newCookbooksFixture(t *testing.T) (*KnowledgeBaseReconciler, client.Client, *agentorcav1alpha1.KnowledgeBase, *corev1.ConfigMap, *corev1.ConfigMap) {
	t.Helper()
	scheme := newBreakerTestScheme(t)
	cm1 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "cookbook-01", Namespace: "test"},
	}
	cm2 := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "cookbook-02", Namespace: "test"},
	}
	mp := &agentorcav1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "local-embed", Namespace: "test"},
		Spec: agentorcav1alpha1.ModelProviderSpec{
			BaseURL:      "http://embed.local",
			LiteLLMModel: "openai/qwen3-embed",
			CredentialsRef: agentorcav1alpha1.SecretKeyRef{
				Name: "embed-secret",
				Key:  "api-key",
			},
		},
	}
	kb := &agentorcav1alpha1.KnowledgeBase{
		ObjectMeta: metav1.ObjectMeta{Name: "cookbooks", Namespace: "test", UID: "kb-uid-1"},
		Spec: agentorcav1alpha1.KnowledgeBaseSpec{
			Embedding: agentorcav1alpha1.EmbeddingConfig{
				ModelSelectorRef: "local-embeddings",
				ChunkSize:        512,
				ChunkOverlap:     64,
			},
			Ingestion: &agentorcav1alpha1.IngestionConfig{
				// SyncIntervalSeconds omitted (0 = one-shot).
				ConfigMapRefs: []agentorcav1alpha1.LocalObjectRef{
					{Name: "cookbook-01"},
					{Name: "cookbook-02"},
				},
			},
		},
		Status: agentorcav1alpha1.KnowledgeBaseStatus{
			EmbeddingModelProvider: "local-embed",
			EmbeddingDimensions:    2560,
			VectorStoreURL:         "http://kb-qdrant-cookbooks:6334",
			CollectionName:         "cookbooks",
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kb, mp, cm1, cm2).Build()
	r := &KnowledgeBaseReconciler{Client: cl, Scheme: scheme}
	return r, cl, kb, cm1, cm2
}

// TestRunSourcesIngestionOneShotNoRecreateLoop pins the cookbook KB regression:
// a one-shot (SyncIntervalSeconds == 0) KnowledgeBase must run its static-source
// ingestion Job once, stop after completion (with stable LastSyncTime), ignore
// ConfigMap metadata-only touches, and re-run once when ConfigMap data changes.
func TestRunSourcesIngestionOneShotNoRecreateLoop(t *testing.T) {
	ctx := context.Background()
	r, cl, kb, cm1, _ := newCookbooksFixture(t)
	jobName := sourcesIngestJobName(kb.Name)

	// 1. Initial reconcile creates the Job with an input-hash annotation.
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("initial runIngestion: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job); err != nil {
		t.Fatalf("expected initial Job %q: %v", jobName, err)
	}
	firstHash := job.Annotations[annotationIngestionInputHash]
	if firstHash == "" {
		t.Fatal("initial Job missing input hash annotation")
	}
	if kb.Status.LastSyncTime != nil {
		t.Fatal("LastSyncTime must stay nil while Job is running")
	}

	// 2. Job succeeds -> cleaned up, sync time & input hash & LastSyncTime stamped.
	job.Status.Succeeded = 1
	if err := cl.Status().Update(ctx, &job); err != nil {
		t.Fatalf("updating Job status: %v", err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("completion runIngestion: %v", err)
	}
	var jobs batchv1.JobList
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected Job cleaned up after completion, found %d", len(jobs.Items))
	}
	if got := kb.Status.IngestionInputHashes[jobName]; got != firstHash {
		t.Fatalf("IngestionInputHashes[%q] = %q, want %q", jobName, got, firstHash)
	}
	if kb.Status.LastSyncTime == nil {
		t.Fatal("LastSyncTime not set after completion")
	}
	firstSyncTime := kb.Status.LastSyncTime.Time

	// 3. Steady-state reconciles must NOT re-create the Job or bump LastSyncTime.
	time.Sleep(10 * time.Millisecond)
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("steady-state runIngestion: %v", err)
	}
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("one-shot loop regressed: recreated %d Job(s) after completion", len(jobs.Items))
	}
	if !kb.Status.LastSyncTime.Time.Equal(firstSyncTime) {
		t.Errorf("steady-state reconcile mutated LastSyncTime: got %v, want %v", kb.Status.LastSyncTime.Time, firstSyncTime)
	}

	// 4. Metadata-only ConfigMap update (e.g. Argo annotation) must NOT re-trigger.
	cm1.Annotations = map[string]string{"argocd.argoproj.io/tracking-id": "test"}
	if err := cl.Update(ctx, cm1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("metadata-only ConfigMap update runIngestion: %v", err)
	}
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("metadata-only ConfigMap edit spuriously created %d Job(s)", len(jobs.Items))
	}

	// 5. Adding cookbook content to cookbook-01 MUST trigger a new ingestion Job.
	cm1.Data = map[string]string{"french-cooking.part01.txt": "Boeuf bourguignon"}
	if err := cl.Update(ctx, cm1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("post-upload runIngestion: %v", err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job); err != nil {
		t.Fatalf("expected re-ingestion Job after ConfigMap data change: %v", err)
	}
	secondHash := job.Annotations[annotationIngestionInputHash]
	if secondHash == "" || secondHash == firstHash {
		t.Fatalf("expected new input hash after ConfigMap edit, got %q (first %q)", secondHash, firstHash)
	}

	// 6. Completing the second Job updates the stored hash and goes quiet again.
	job.Status.Succeeded = 1
	if err := cl.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("second completion runIngestion: %v", err)
	}
	if got := kb.Status.IngestionInputHashes[jobName]; got != secondHash {
		t.Fatalf("IngestionInputHashes[%q] = %q, want %q", jobName, got, secondHash)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("post-second-completion runIngestion: %v", err)
	}
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("recreated %d Job(s) after second completion", len(jobs.Items))
	}
}

// TestRunSourcesIngestionMidFlightConfigMapUpdateNotLost ensures a ConfigMap
// edit that lands while an ingestion Job is running is NOT swallowed when that
// Job finishes: the controller stamps the Job's own input hash and launches a
// follow-up Job for the newer ConfigMap contents.
func TestRunSourcesIngestionMidFlightConfigMapUpdateNotLost(t *testing.T) {
	ctx := context.Background()
	r, cl, kb, _, cm2 := newCookbooksFixture(t)
	jobName := sourcesIngestJobName(kb.Name)

	// Start Job #1 for empty slots (hash H1).
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatal(err)
	}
	var job batchv1.Job
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job); err != nil {
		t.Fatal(err)
	}
	h1 := job.Annotations[annotationIngestionInputHash]

	// Upload a book into cookbook-02 while Job #1 is still running (live hash H2).
	cm2.Data = map[string]string{"pasta.part01.txt": "Cacio e pepe"}
	if err := cl.Update(ctx, cm2); err != nil {
		t.Fatal(err)
	}

	// Job #1 finishes -> must record H1 (not H2).
	job.Status.Succeeded = 1
	if err := cl.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatal(err)
	}
	if got := kb.Status.IngestionInputHashes[jobName]; got != h1 {
		t.Fatalf("recorded hash = %q, want in-flight job's hash %q", got, h1)
	}

	// Next reconcile sees live H2 != H1 -> launches follow-up Job #2.
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatal(err)
	}
	var job2 batchv1.Job
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job2); err != nil {
		t.Fatalf("expected follow-up Job for mid-flight ConfigMap edit: %v", err)
	}
	h2 := job2.Annotations[annotationIngestionInputHash]
	if h2 == "" || h2 == h1 {
		t.Fatalf("follow-up Job hash = %q, want distinct from %q", h2, h1)
	}

	// Completing Job #2 records H2 and quiets the controller.
	job2.Status.Succeeded = 1
	if err := cl.Status().Update(ctx, &job2); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatal(err)
	}
	var jobs batchv1.JobList
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected steady state after follow-up Job, got %d Job(s)", len(jobs.Items))
	}
}

// TestRunSourcesIngestionPreUpgradeJobStopsLoop verifies that an in-flight
// Job created before the operator upgrade (lacking the input-hash annotation)
// populates IngestionInputHashes on completion and stops the loop immediately.
func TestRunSourcesIngestionPreUpgradeJobStopsLoop(t *testing.T) {
	ctx := context.Background()
	r, cl, kb, _, _ := newCookbooksFixture(t)
	jobName := sourcesIngestJobName(kb.Name)

	legacyJob := succeededIngestJob(jobName)
	if err := cl.Create(ctx, legacyJob); err != nil {
		t.Fatal(err)
	}

	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("handling pre-upgrade Job: %v", err)
	}
	if kb.Status.IngestionInputHashes[jobName] == "" {
		t.Fatal("expected pre-upgrade Job completion to populate IngestionInputHashes")
	}

	// Next reconcile must not create another Job.
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("post-upgrade steady-state runIngestion: %v", err)
	}
	var jobs batchv1.JobList
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected 0 Jobs after pre-upgrade Job completed, got %d", len(jobs.Items))
	}
}

// TestRunMCPIngestionOneShotNoRecreateLoop verifies one-shot MCP sources also
// stop after completing and re-run once if their MCP ingestion spec changes.
func TestRunMCPIngestionOneShotNoRecreateLoop(t *testing.T) {
	ctx := context.Background()
	scheme := newBreakerTestScheme(t)

	server := &agentorcav1alpha1.MCPServer{
		ObjectMeta: metav1.ObjectMeta{Name: "docs-mcp", Namespace: "test"},
		Spec: agentorcav1alpha1.MCPServerSpec{
			AllowedAgents: []string{ControllerPrincipal},
		},
	}
	tool := &agentorcav1alpha1.Tool{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "docs-tool",
			Namespace: "test",
			Labels: map[string]string{
				LabelManagedBy: LabelManagedByMCPServer,
				LabelMCPServer: "docs-mcp",
			},
		},
		Spec: agentorcav1alpha1.ToolSpec{
			MCPConfig: &agentorcav1alpha1.MCPConfig{
				Transport: "http",
				URL:       "http://docs-mcp.test.svc:8080/mcp",
			},
		},
	}
	mp := &agentorcav1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "local-embed", Namespace: "test"},
		Spec: agentorcav1alpha1.ModelProviderSpec{
			BaseURL:      "http://embed.local",
			LiteLLMModel: "openai/qwen3-embed",
			CredentialsRef: agentorcav1alpha1.SecretKeyRef{
				Name: "embed-secret",
				Key:  "api-key",
			},
		},
	}
	kb := &agentorcav1alpha1.KnowledgeBase{
		ObjectMeta: metav1.ObjectMeta{Name: "docs", Namespace: "test", UID: "kb-uid-mcp"},
		Spec: agentorcav1alpha1.KnowledgeBaseSpec{
			Embedding: agentorcav1alpha1.EmbeddingConfig{
				ModelSelectorRef: "local-embeddings",
				ChunkSize:        512,
				ChunkOverlap:     64,
			},
			Ingestion: &agentorcav1alpha1.IngestionConfig{
				MCP: []agentorcav1alpha1.MCPIngestionSource{
					{
						MCPServerRef: "docs-mcp",
						Fetch: agentorcav1alpha1.MCPToolCall{
							Tool:      "get_doc",
							Arguments: &runtime.RawExtension{Raw: []byte(`{"id":"1"}`)},
						},
					},
				},
			},
		},
		Status: agentorcav1alpha1.KnowledgeBaseStatus{
			EmbeddingModelProvider: "local-embed",
			EmbeddingDimensions:    1536,
			VectorStoreURL:         "http://kb-qdrant-docs:6334",
			CollectionName:         "docs",
		},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(kb, server, tool, mp).Build()
	r := &KnowledgeBaseReconciler{Client: cl, Scheme: scheme}
	jobName := mcpIngestJobName(kb.Name, 0)

	// 1. Creates initial MCP Job.
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("initial MCP runIngestion: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job); err != nil {
		t.Fatalf("expected MCP Job %q: %v", jobName, err)
	}

	// 2. Completes -> cleaned up, hash recorded.
	job.Status.Succeeded = 1
	if err := cl.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("MCP completion runIngestion: %v", err)
	}

	// 3. Steady state -> no new Job.
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("MCP steady-state runIngestion: %v", err)
	}
	var jobs batchv1.JobList
	if err := cl.List(ctx, &jobs, client.InNamespace("test")); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("one-shot MCP source recreated %d Job(s)", len(jobs.Items))
	}

	// 4. Editing MCP fetch args -> re-triggers once.
	kb.Spec.Ingestion.MCP[0].Fetch.Arguments = &runtime.RawExtension{Raw: []byte(`{"id":"2"}`)}
	if _, err := r.runIngestion(ctx, kb); err != nil {
		t.Fatalf("MCP spec-change runIngestion: %v", err)
	}
	if err := cl.Get(ctx, client.ObjectKey{Name: jobName, Namespace: "test"}, &job); err != nil {
		t.Fatalf("expected MCP Job after spec edit: %v", err)
	}
}
