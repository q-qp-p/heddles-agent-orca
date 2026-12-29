package apiserver

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Every page must equal the same slice of the full merged list, and reading it
// must not take more archived rows than the page plus the pinned runs.
func TestMergeRunPage(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(minute int, source string) runPageRow {
		return runPageRow{
			Name:      fmt.Sprintf("run-%02d", minute),
			StartTime: base.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339),
			Source:    source,
		}
	}
	// Which of 12 runs are held only by the cluster: none, newest, spread, oldest, all.
	for _, held := range [][]int{{}, {11, 10}, {11, 6, 1}, {1, 0}, {11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}} {
		var all, pinned, archived []runPageRow
		for m := 11; m >= 0; m-- {
			if slices.Contains(held, m) {
				pinned = append(pinned, row(m, runSourceLive))
				all = append(all, row(m, runSourceLive))
				continue
			}
			archived = append(archived, row(m, runSourceArchived))
			all = append(all, row(m, runSourceArchived))
		}
		for limit := 1; limit <= 6; limit++ {
			for offset := 0; offset <= 14; offset++ {
				read := func(skip, want int) ([]runPageRow, int, error) {
					if want > limit+len(pinned) {
						t.Fatalf("read %d archived rows for a page of %d", want, limit)
					}
					return window(archived, skip, want), len(archived), nil
				}
				got, total, err := mergeRunPage(pinned, read, offset, limit)
				if err != nil {
					t.Fatal(err)
				}
				if total != len(all) {
					t.Fatalf("held %v: total %d, want %d", held, total, len(all))
				}
				if want := window(all, offset, limit); !slices.Equal(got, want) {
					t.Fatalf("held %v offset %d limit %d: got %v, want %v", held, offset, limit, got, want)
				}
			}
		}
	}
}
