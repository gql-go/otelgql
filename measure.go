package otelgql

import (
	"sync"

	"github.com/gql-go/graphql"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// measured holds the attributes of the measurements of one type of operation,
// or of one batch, made once: building them for each request is most of what
// recording a metric costs.
type measured struct {
	// ok has the attributes alone, and failed has them with the error.type of
	// each rank of kinds, the last one being that of the other errors. They are
	// slices, as the instruments take them, so that a call allocates none.
	ok     []metric.RecordOption
	failed [len(kinds) + 1][]metric.RecordOption
	// counted is ok for a counter.
	counted []metric.AddOption

	// attrs is set in place of failed for what is not kept, which makes the
	// options of a failure only when it has one.
	attrs []attribute.KeyValue
}

// newMeasured returns the options for attrs. With kept, those of every failure
// are made too, for the calls to come.
func newMeasured(kept bool, attrs ...attribute.KeyValue) *measured {
	ok := metric.WithAttributeSet(attribute.NewSet(attrs...))
	m := &measured{ok: []metric.RecordOption{ok}, counted: []metric.AddOption{ok}}
	if !kept {
		m.attrs = attrs
		return m
	}
	for rank := range m.failed {
		m.failed[rank] = failedOption(attrs, rank)
	}
	return m
}

func failedOption(attrs []attribute.KeyValue, rank int) []metric.RecordOption {
	with := append(attrs[:len(attrs):len(attrs)], typeOf(rank))
	return []metric.RecordOption{metric.WithAttributeSet(attribute.NewSet(with...))}
}

// failure returns the options of a measurement that failed with the error.type
// of rank.
func (m *measured) failure(rank int) []metric.RecordOption {
	if m.attrs != nil {
		return failedOption(m.attrs, rank)
	}
	return m.failed[rank]
}

// maxBatches is the most batches whose names are kept. They are the fields
// with a batch resolver and the loaders of the application, so more than these
// means names made for each request, which are not kept.
const maxBatches = 1000

type batchKey struct {
	loader bool
	name   string
}

// batch is what is recorded for the calls of one batch resolver, or for the
// fetches of one loader.
type batch struct {
	span    string
	process attribute.KeyValue
	size    attribute.Key
	// nameKey is the attribute of the span for name, which may be empty.
	nameKey  attribute.Key
	name     string
	measured *measured
}

// batches holds the batches seen, by kind and name.
type batches struct {
	mu   sync.RWMutex
	seen map[batchKey]*batch
}

func (b *batches) of(info graphql.BatchInfo) *batch {
	key := batchKey{loader: info.Kind == graphql.BatchLoader, name: info.Name}
	b.mu.RLock()
	found, full := b.seen[key], len(b.seen) >= maxBatches
	b.mu.RUnlock()
	if found != nil {
		return found
	}
	// The metrics name both kinds alike, and the spans of loaders as the draft
	// of the conventions does.
	made := &batch{span: spanBatch, process: processingBatch, size: keyBatchSize, nameKey: keyFieldCoordinate, name: key.name}
	kind := "field"
	if key.loader {
		made.span, made.process, made.size, made.nameKey = spanLoaderBatch, processingLoader, keyLoaderBatchSize, keyLoaderName
		kind = "loader"
	}
	attrs := []attribute.KeyValue{keyBatchKind.String(kind)}
	if key.name != "" {
		made.span += " " + key.name
		attrs = append(attrs, keyBatchName.String(key.name))
	}
	// Nothing is removed, so once full it stays full: no need to wait for the
	// lock, or to make what only later calls would use.
	made.measured = newMeasured(!full, attrs...)
	if full {
		return made
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if found := b.seen[key]; found != nil {
		return found
	}
	if len(b.seen) < maxBatches {
		b.seen[key] = made
	}
	return made
}
