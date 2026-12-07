package gitstore

import (
	"context"
	"reflect"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// The canonical and tracking task namespaces are listed by one Git process
// wherever both are needed, and the combined listing answers exactly what the
// two single-namespace listings answer: the same refs, and the same ignored
// names from the tracking side.
func TestCanonicalAndTrackingTaskRefsAreListedByOneProcess(t *testing.T) {
	t.Parallel()
	repository, config := writeRepository(t)
	ctx := context.Background()
	snapshot, pack, _ := writeRoot(t, repository, config)
	gitOutput(t, repository, "update-ref", trackingTaskRefPrefix+pack.TaskID, snapshot.Head)
	gitOutput(t, repository, "update-ref", trackingTaskRefPrefix+"NEW-01K0M6B8A4FTT8C39MXXYTW7D9", snapshot.Head)

	canonicalWant, _, err := repository.listOwnedTaskRefs(ctx, config, taskRefPrefix)
	if err != nil {
		t.Fatal(err)
	}
	trackingWant, ignoredWant, err := repository.listOwnedTaskRefs(ctx, config, trackingTaskRefPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(canonicalWant) != 1 || len(trackingWant) != 1 || len(ignoredWant) != 1 {
		t.Fatalf("fixture = (%#v, %#v, %#v), want one canonical ref, one tracking ref and one ignored name",
			canonicalWant, trackingWant, ignoredWant)
	}

	var commands [][]string
	repository.commandObserver = func(args []string) {
		commands = append(commands, append([]string(nil), args...))
	}
	canonical, tracking, ignored, err := repository.listCanonicalAndTrackingTaskRefs(ctx, config, trackingTaskRefPrefix)
	repository.commandObserver = nil
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(canonical, canonicalWant) || !reflect.DeepEqual(tracking, trackingWant) || !reflect.DeepEqual(ignored, ignoredWant) {
		t.Fatalf("combined listing = (%#v, %#v, %#v), want (%#v, %#v, %#v)",
			canonical, tracking, ignored, canonicalWant, trackingWant, ignoredWant)
	}
	if got := countCommand(commands, "for-each-ref", "--format="+taskRefFormat, taskRefPrefix, trackingTaskRefPrefix); got != 1 || len(commands) != 1 {
		t.Fatalf("commands = %v, want one for-each-ref naming both namespaces", commands)
	}

	// A name the canonical namespace does not own still fails the whole
	// listing, as it fails the canonical listing alone.
	gitOutput(t, repository, "update-ref", taskRefPrefix+"NEW-01K0M6B8A4FTT8C39MXXYTW7D9", snapshot.Head)
	if _, _, _, err := repository.listCanonicalAndTrackingTaskRefs(ctx, config, trackingTaskRefPrefix); core.CategoryOf(err) != core.CategoryCorruptData {
		t.Fatalf("combined listing with an unowned canonical ref error = %v, want corrupt data", err)
	}
}

func TestSplitTaskRefListingRefusesARecordOutsideBothNamespaces(t *testing.T) {
	t.Parallel()
	for name, contents := range map[string][]byte{
		"outside":      []byte("refs/workbook/config\x00abc\x00\n"),
		"unterminated": []byte(taskRefPrefix + "WB-01K0M6B8A4FTT8C39MXXYTW7D1\x00abc\x00"),
	} {
		if _, _, err := splitTaskRefListing(contents, trackingTaskRefPrefix); core.CategoryOf(err) != core.CategoryCorruptData {
			t.Fatalf("%s: splitTaskRefListing() error = %v, want corrupt data", name, err)
		}
	}
	canonical, tracking, err := splitTaskRefListing([]byte(
		taskRefPrefix+"a\x00x\x00\n"+trackingTaskRefPrefix+"b\x00y\x00\n"+taskRefPrefix+"c\x00z\x00\n"), trackingTaskRefPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical) != taskRefPrefix+"a\x00x\x00\n"+taskRefPrefix+"c\x00z\x00\n" || string(tracking) != trackingTaskRefPrefix+"b\x00y\x00\n" {
		t.Fatalf("split = (%q, %q)", canonical, tracking)
	}
}
