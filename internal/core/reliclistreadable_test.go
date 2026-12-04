package core

import (
	"context"
	"reflect"
	"testing"
)

// refusingTipReader refuses every tip read that includes one of refused, as
// the Git store refuses a whole batch over one damaged relic, and counts the
// reads it is asked for.
type refusingTipReader struct {
	*memoryRelicStore
	refused map[string]Category
	batches int
}

func (r *refusingTipReader) ReadRelicTips(ctx context.Context, config ProjectConfig, heads []RelicHead) ([]RelicSnapshot, error) {
	r.batches++
	for _, head := range heads {
		if category, found := r.refused[head.RelicID]; found {
			return nil, Errorf(category, "relic %s: refused", head.RelicID)
		}
	}
	return r.memoryRelicStore.ReadRelicTips(ctx, config, heads)
}

// ListReadable lists every relic the reader does not refuse and returns the
// refused ones, in relic ID order, in fewer reads than one per relic.
func TestListReadableLeavesOutTheRelicsTheReaderRefuses(t *testing.T) {
	t.Parallel()
	store := newMemoryRelicStore()
	var ids []string
	for number := 1; number <= 16; number++ {
		snapshot := relicSnapshotForTest(t, number, "spec", nil, false, false)
		store.put(snapshot)
		ids = append(ids, snapshot.Record.State.RelicID)
	}
	reader := &refusingTipReader{memoryRelicStore: store, refused: map[string]Category{
		ids[11]: CategoryCorruptData, ids[4]: CategoryNewerWriter,
	}}
	service := newRelicTestService(store, nil)
	service.Reader = reader

	summaries, unread, err := service.ListReadable(context.Background(), RelicListFilter{})
	if err != nil {
		t.Fatalf("ListReadable() error = %v", err)
	}
	if want := []string{ids[4], ids[11]}; !reflect.DeepEqual(unread, want) {
		t.Fatalf("ListReadable() unread = %v, want %v", unread, want)
	}
	var listed []string
	for _, summary := range summaries {
		listed = append(listed, summary.ID)
	}
	want := append(append(append([]string(nil), ids[:4]...), ids[5:11]...), ids[12:]...)
	if !reflect.DeepEqual(listed, want) {
		t.Fatalf("ListReadable() listed %v, want %v", listed, want)
	}
	if reader.batches >= len(ids) {
		t.Fatalf("ListReadable() made %d reads for %d relics", reader.batches, len(ids))
	}

	if _, err := service.List(context.Background(), RelicListFilter{}); CategoryOf(err) != CategoryNewerWriter &&
		CategoryOf(err) != CategoryCorruptData {
		t.Fatalf("List() error = %v, want the refusal", err)
	}
}

// A read that says nothing about one relic fails ListReadable.
func TestListReadableFailsOnAnOperationalRead(t *testing.T) {
	t.Parallel()
	store := newMemoryRelicStore()
	snapshot := relicSnapshotForTest(t, 1, "spec", nil, false, false)
	store.put(snapshot)
	service := newRelicTestService(store, nil)
	service.Reader = &refusingTipReader{memoryRelicStore: store, refused: map[string]Category{
		snapshot.Record.State.RelicID: CategoryOperational,
	}}
	if _, _, err := service.ListReadable(context.Background(), RelicListFilter{}); CategoryOf(err) != CategoryOperational {
		t.Fatalf("ListReadable() error = %v, want the operational failure", err)
	}
}
