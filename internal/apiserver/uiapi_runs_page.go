package apiserver

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	agentorcav1alpha1 "github.com/heddles/agent-orca/api/v1alpha1"
	"github.com/heddles/agent-orca/internal/postgresql"
	"github.com/heddles/agent-orca/internal/schedule"
)

const (
	defaultRunPageSize = 10
	maxRunPageSize     = 200

	// runArchivedCondition is set by the controller once a run is in the archive.
	runArchivedCondition = "Archived"

	runSourceLive     = "live"
	runSourceArchived = "archived"
	startedByPeople   = "people"
	startedBySchedule = "schedule"
)

// runPageRow is one row of the Runs screen.
type runPageRow struct {
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	AgentRef       string `json:"agentRef"`
	Phase          string `json:"phase"`
	SpendUSD       string `json:"spendUSD"`
	StartTime      string `json:"startTime,omitempty"`
	CompletionTime string `json:"completionTime,omitempty"`
	Input          string `json:"input,omitempty"`
	ParentRunRef   string `json:"parentRunRef,omitempty"`
	Trigger        string `json:"trigger,omitempty"`
	// Source is "live" while the AgentRun is in the cluster, else "archived".
	Source string `json:"source"`
}

type runPage struct {
	Runs              []runPageRow `json:"runs"`
	Total             int          `json:"total"`
	Limit             int          `json:"limit"`
	Offset            int          `json:"offset"`
	HistoryConfigured bool         `json:"historyConfigured"`
	// HistoryError says past runs could not be read; runs then holds only what
	// is in the cluster.
	HistoryError string `json:"historyError,omitempty"`
}

type runPageFilter struct {
	phase, agent, search, source, startedBy string
}

func (f runPageFilter) matches(row runPageRow) bool {
	contains := func(s, sub string) bool { return strings.Contains(strings.ToLower(s), strings.ToLower(sub)) }
	switch {
	case f.phase != "" && row.Phase != f.phase,
		f.agent != "" && !contains(row.AgentRef, f.agent),
		f.search != "" && !contains(row.Name, f.search) && !contains(row.Input, f.search),
		f.startedBy == startedBySchedule && row.Trigger != triggerSchedule,
		f.startedBy == startedByPeople && row.Trigger == triggerSchedule:
		return false
	}
	return true
}

func liveRunRow(run *agentorcav1alpha1.AgentRun) runPageRow {
	row := runPageRow{
		Name:         run.Name,
		Namespace:    run.Namespace,
		AgentRef:     run.Spec.AgentRef,
		Phase:        string(run.Status.Phase),
		SpendUSD:     run.Status.SpendUSD,
		ParentRunRef: run.Spec.ParentRunRef,
		Input:        truncateRunes(run.Spec.Input, postgresql.HistoryInputChars),
		Source:       runSourceLive,
	}
	if run.Labels[schedule.LabelSchedule] != "" {
		row.Trigger = triggerManual
		if strings.HasPrefix(run.Annotations[AnnotationCreatedBy], schedule.ActorPrefix) {
			row.Trigger = triggerSchedule
		}
	}
	if run.Status.StartTime != nil {
		row.StartTime = run.Status.StartTime.UTC().Format(time.RFC3339)
	}
	if run.Status.CompletionTime != nil {
		row.CompletionTime = run.Status.CompletionTime.UTC().Format(time.RFC3339)
	}
	return row
}

// startedAt orders rows. A live run with no start time has only just been
// created, so it counts as the newest.
func (r runPageRow) startedAt() time.Time {
	if t, err := time.Parse(time.RFC3339, r.StartTime); err == nil {
		return t
	}
	if r.Source == runSourceLive {
		return time.Unix(1<<60, 0)
	}
	return time.Time{}
}

func newestFirst(a, b runPageRow) int {
	if c := b.startedAt().Compare(a.startedAt()); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// window returns at most limit rows of rows, starting at offset.
func window(rows []runPageRow, offset, limit int) []runPageRow {
	start := min(max(offset, 0), len(rows))
	return rows[start:min(start+limit, len(rows))]
}

// historyReader returns up to limit archived rows from offset, and how many match.
type historyReader func(offset, limit int) ([]runPageRow, int, error)

// mergeRunPage cuts one page out of the runs held only by the cluster (pinned,
// newest first) and the archive, reading no more archived rows than the page and
// the pinned runs need. The archive must not contain any pinned run.
func mergeRunPage(pinned []runPageRow, read historyReader, offset, limit int) ([]runPageRow, int, error) {
	// At least offset-len(pinned) archived rows sit before the page.
	skip := max(offset-len(pinned), 0)
	archived, total, err := read(skip, limit+len(pinned))
	if err != nil {
		return nil, 0, err
	}
	if skip > 0 && len(archived) == 0 {
		// The offset is past every run.
		return nil, total + len(pinned), nil
	}
	// Pinned runs newer than the first row read sit before it too.
	newer := 0
	if skip > 0 {
		for newer < len(pinned) && newestFirst(pinned[newer], archived[0]) < 0 {
			newer++
		}
	}
	// Merge without re-sorting the archived rows: their order is the store's.
	rest := pinned[newer:]
	merged := make([]runPageRow, 0, len(rest)+len(archived))
	for _, row := range archived {
		for len(rest) > 0 && newestFirst(rest[0], row) < 0 {
			merged, rest = append(merged, rest[0]), rest[1:]
		}
		merged = append(merged, row)
	}
	merged = append(merged, rest...)
	return window(merged, offset-skip-newer, limit), total + len(pinned), nil
}

// handleListRunPage returns one page of runs, newest first, from the cluster and
// the archive together.
func (s *UIServer) handleListRunPage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	limit, _ := strconv.Atoi(query.Get("limit"))
	offset, _ := strconv.Atoi(query.Get("offset"))
	if limit <= 0 {
		limit = defaultRunPageSize
	}
	limit, offset = min(limit, maxRunPageSize), max(offset, 0)
	filter := runPageFilter{
		phase:     query.Get("phase"),
		agent:     strings.TrimSpace(query.Get("agentRef")),
		search:    strings.TrimSpace(query.Get("search")),
		source:    query.Get("source"),
		startedBy: query.Get("startedBy"),
	}

	// The list comes from the manager's cache, so it costs no API server call.
	var list agentorcav1alpha1.AgentRunList
	var namespaces []string
	if tenant, ok := TenantFromContext(r.Context()); ok && tenant != nil {
		var err error
		if list, err = listRunsInNamespaces(r.Context(), s.crdClient, tenant); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		namespaces = tenantNamespaces(tenant)
	} else {
		ns := query.Get("namespace")
		if err := s.crdClient.List(r.Context(), &list, nsListOpts(ns)...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if ns != "" {
			namespaces = []string{ns}
		}
	}
	if !wantsEval(r) {
		if err := dropEvalObjects(&list); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	page := s.runPageFrom(r.Context(), list.Items, namespaces, filter, wantsEval(r), offset, limit)
	jsonResponse(w, page)
}

func (s *UIServer) runPageFrom(ctx context.Context, runs []agentorcav1alpha1.AgentRun, namespaces []string,
	filter runPageFilter, includeEval bool, offset, limit int) runPage {
	page := runPage{Limit: limit, Offset: offset, HistoryConfigured: s.pgStore != nil}
	// Schedules are only recorded on the AgentRun, and "live" means it exists.
	clusterOnly := s.pgStore == nil || filter.source == runSourceLive || filter.startedBy == startedBySchedule

	byKey := make(map[string]runPageRow, len(runs))
	var all, pinned []runPageRow
	var exclude []string
	for i := range runs {
		row := liveRunRow(&runs[i])
		key := row.Namespace + "/" + row.Name
		byKey[key] = row
		matches := filter.matches(row)
		if matches {
			all = append(all, row)
		}
		// A run the archive does not hold yet is listed from the cluster.
		unarchived := !postgresql.IsTerminalPhase(runs[i].Status.Phase) ||
			!meta.IsStatusConditionTrue(runs[i].Status.Conditions, runArchivedCondition)
		switch {
		case filter.source == runSourceArchived:
			exclude = append(exclude, key)
		case unarchived:
			exclude = append(exclude, key)
			if matches {
				pinned = append(pinned, row)
			}
		case !matches:
			// The cluster copy is the one the filters judge.
			exclude = append(exclude, key)
		}
	}
	slices.SortStableFunc(all, newestFirst)
	slices.SortStableFunc(pinned, newestFirst)

	fromCluster := func() runPage {
		if filter.source == runSourceArchived {
			all = nil
		}
		page.Runs = append([]runPageRow{}, window(all, offset, limit)...)
		page.Total = len(all)
		return page
	}
	if clusterOnly {
		return fromCluster()
	}

	read := func(skip, want int) ([]runPageRow, int, error) {
		rows := []runPageRow{}
		total := 0
		for {
			res, err := s.pgStore.QueryHistory(pgScope(ctx), postgresql.HistoryQuery{
				Limit:         want - len(rows),
				Offset:        skip + len(rows),
				Phase:         filter.phase,
				AgentContains: filter.agent,
				Search:        filter.search,
				Namespaces:    namespaces,
				ExcludeKeys:   exclude,
				IncludeEval:   includeEval,
			})
			if err != nil {
				return nil, 0, err
			}
			total = res.Total
			for i := range res.Runs {
				rows = append(rows, archivedRunRow(&res.Runs[i], byKey))
			}
			// The store caps one read, so a large page takes more than one.
			if len(res.Runs) == 0 || len(rows) >= want || skip+len(rows) >= total {
				return rows, total, nil
			}
		}
	}
	rows, total, err := mergeRunPage(pinned, read, offset, limit)
	if err != nil {
		slog.Error("querying run history", "err", err)
		page.HistoryError = "querying run history: " + err.Error()
		return fromCluster()
	}
	page.Runs, page.Total = append([]runPageRow{}, rows...), total
	return page
}

// archivedRunRow is an archived row, shown as live while its AgentRun exists.
func archivedRunRow(res *postgresql.HistoryResult, live map[string]runPageRow) runPageRow {
	if row, ok := live[res.Namespace+"/"+res.Name]; ok {
		return row
	}
	row := runPageRow{
		Name:           res.Name,
		Namespace:      res.Namespace,
		AgentRef:       res.AgentRef,
		Phase:          res.Phase,
		SpendUSD:       res.SpendUSD,
		StartTime:      formatTimePtr(res.StartTime),
		Input:          res.Input,
		ParentRunRef:   res.ParentRunRef,
		CompletionTime: formatTimePtr(res.CompletionTime),
		Source:         runSourceArchived,
	}
	return row
}
