package syncloop

import (
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// A relic replay can report a conflict on each of several parts. The watcher
// keeps each, acknowledges them together, and expires each by the tip it was
// recorded at.
func TestRelicConflictSetKeepsOneConflictPerPart(t *testing.T) {
	t.Parallel()
	const relicID = "WB-R-01M8C9ZXDWW3JVW2CPRETKSKC1"
	entry := func(part, head string) RelicConflictEntry {
		return RelicConflictEntry{RelicConflict: core.RelicConflict{RelicID: relicID, Type: core.RelicConflictBody, Part: part}, Head: head}
	}
	set := newConflictSet[RelicConflictEntry]()
	if !set.add(entry("p", "h1")) || !set.add(entry("q", "h1")) {
		t.Fatal("add() of two parts' conflicts reported one as known")
	}
	if set.add(entry("q", "h1")) {
		t.Fatal("add() of the same conflict again reported it as new")
	}
	if got := set.list(); len(got) != 2 || got[0].Part != "p" || got[1].Part != "q" {
		t.Fatalf("list() = %+v, want both parts", got)
	}
	if !set.acknowledge(relicID, nil) || len(set.list()) != 0 {
		t.Fatalf("acknowledge() left %+v, want both dropped", set.list())
	}

	set.add(entry("p", "h1"))
	set.add(entry("q", "h2"))
	set.expire(map[string]string{relicID: "h2"})
	if got := set.list(); len(got) != 1 || got[0].Part != "q" {
		t.Fatalf("expire() left %+v, want only the conflict recorded at the current tip", got)
	}
	set.expire(map[string]string{"WB-R-other": ""})
	if len(set.list()) != 1 {
		t.Fatal("expire() of another relic dropped this one's conflict")
	}
}
