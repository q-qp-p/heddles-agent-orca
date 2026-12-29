package apiserver

import (
	"testing"

	"github.com/heddles/agent-orca/internal/postgresql"
)

func TestToUIBoardSummaryActiveRunCount(t *testing.T) {
	t.Parallel()
	board := postgresql.Board{ID: "brd-1", Namespace: "team-a", Status: postgresql.BoardOpen}
	cases := []struct {
		name       string
		members    []postgresql.BoardMember
		wantActive int
	}{
		{name: "no members", members: nil, wantActive: 0},
		{name: "idle members", members: []postgresql.BoardMember{{AgentName: "alice"}, {AgentName: "bob"}}, wantActive: 0},
		{
			name: "two runs in flight",
			members: []postgresql.BoardMember{
				{AgentName: "alice", ActiveWakeRunID: "run-1"},
				{AgentName: "bob"},
				{AgentName: "carol", ActiveWakeRunID: "run-2"},
			},
			wantActive: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := toUIBoardSummary(board, tc.members)
			if got.ActiveRunCount != tc.wantActive {
				t.Errorf("ActiveRunCount = %d, want %d", got.ActiveRunCount, tc.wantActive)
			}
			if got.MemberCount != len(tc.members) {
				t.Errorf("MemberCount = %d, want %d", got.MemberCount, len(tc.members))
			}
		})
	}
}
