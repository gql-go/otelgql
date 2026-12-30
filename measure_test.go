package otelgql

import (
	"fmt"
	"testing"

	"github.com/gql-go/graphql"
)

// The batches kept stop at maxBatches. One beyond that is made for each call,
// with the same names, and without the options of failures it may not need.
func TestBatchesKept(t *testing.T) {
	b := &batches{seen: map[batchKey]*batch{}}
	info := func(i int) graphql.BatchInfo {
		return graphql.BatchInfo{Kind: graphql.BatchLoader, Name: fmt.Sprint("loader", i)}
	}
	var kept *batch
	for i := range maxBatches {
		first := b.of(info(i))
		if i == 0 {
			kept = first
		}
		if again := b.of(info(i)); again != first {
			t.Fatalf("batch %d is made again", i)
		}
		if first.measured.attrs != nil || first.measured.failed[0] == nil {
			t.Fatalf("batch %d has no options for failures", i)
		}
	}
	if len(b.seen) != maxBatches {
		t.Fatalf("%d batches kept, want %d", len(b.seen), maxBatches)
	}

	over := b.of(info(maxBatches))
	if again := b.of(info(maxBatches)); again == over || len(b.seen) != maxBatches {
		t.Errorf("a batch beyond the limit is kept: %d", len(b.seen))
	}
	if over.span != "GraphQL DataLoader Batch loader1000" || over.name != "loader1000" || over.nameKey != keyLoaderName {
		t.Errorf("batch beyond the limit: %+v", over)
	}
	if over.measured.failed[0] != nil || len(over.measured.failure(0)) != 1 || len(over.measured.ok) != 1 {
		t.Errorf("options of the batch beyond the limit: %+v", over.measured)
	}
	// Those kept are still found.
	if b.of(info(0)) != kept {
		t.Error("a kept batch is made again once the limit is reached")
	}
}
