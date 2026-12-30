package otelgql

import (
	"context"
	"fmt"

	"github.com/gql-go/graphql"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type config struct {
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider

	spanKind       trace.SpanKind
	nameInSpanName bool
	nameInMetrics  bool
	errorMessages  bool
	phases         bool
	fieldPaths     bool
	document       bool
	redact         func(string) string
	documentHash   bool
	signature      bool
	fields         func(*graphql.ResolveInfo) bool
	fieldDepth     int
	attributes     func(context.Context, graphql.OperationInfo) []attribute.KeyValue
}

// Option configures the Extension that New returns.
type Option func(*config)

// WithTracerProvider sets the provider of the tracer. The default is the
// global one.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(c *config) { c.tracerProvider = provider }
}

// WithMeterProvider sets the provider of the meter. The default is the global
// one.
func WithMeterProvider(provider metric.MeterProvider) Option {
	return func(c *config) { c.meterProvider = provider }
}

// WithSpanKind sets the kind of the span of an operation, which is
// trace.SpanKindInternal by default, for a span of the HTTP server to be around
// it. Use trace.SpanKindServer when nothing else records the request.
func WithSpanKind(kind trace.SpanKind) Option {
	return func(c *config) { c.spanKind = kind }
}

// WithOperationNameInSpanName names the span of an operation after its type
// and name, as in "query GetUser". Clients choose the names, so use it only
// when the operations are known, such as with persisted queries.
func WithOperationNameInSpanName() Option {
	return func(c *config) { c.nameInSpanName = true }
}

// WithOperationNameInMetrics adds the graphql.operation.name attribute to the
// durations of requests and of subscription events and to the error count; the
// active requests and the stages never have it. Clients choose the names, and
// each one makes a new series, so use it only when the operations are known.
func WithOperationNameInMetrics() Option {
	return func(c *config) { c.nameInMetrics = true }
}

// WithPhases records the stages of each request: the parsing and the validation
// of its document as spans below that of the operation, and the duration of
// each, and of the execution, in graphql.server.processing.duration. The
// execution is timed between the hooks of this extension, so it includes the
// start hooks of the extensions registered after it and the finish functions
// of those registered before it. With a
// plan from a PlanCache, the first two take almost no time and are marked with
// graphql.plan.cached.
func WithPhases() Option {
	return func(c *config) { c.phases = true }
}

// WithErrorMessages records the messages of the errors in the spans. A message
// may hold values that the client sent or that a resolver put in it, and it is
// recorded as it was before any ErrorPresenter of the application. That of an
// invalid variable quotes its value.
func WithErrorMessages() Option {
	return func(c *config) { c.errorMessages = true }
}

// WithFieldPaths records where in the result a field is, such as
// users[0].name, in its span and in the events of its errors. Clients choose
// the aliases in a path, so it may hold what they wrote.
func WithFieldPaths() Option {
	return func(c *config) { c.fieldPaths = true }
}

// WithDocument records the text of the request as the graphql.document
// attribute of its span. With a nil redact, the text is that of
// graphql.RedactLiterals: numbers, strings, lists and input objects are replaced,
// and names, aliases, enum values and booleans stay; a request that does not
// parse has no text. Otherwise redact receives the text as sent and returns
// the one to record, and an empty one is left out. It is called only for the
// requests whose span is recorded, concurrently for concurrent requests, and
// when it panics the text is left out.
func WithDocument(redact func(document string) string) Option {
	return func(c *config) { c.document, c.redact = true, redact }
}

// WithDocumentHash records the SHA-256 of the text of the request as sent, as
// "sha256:" and its hexadecimal digits, in the graphql.document.hash attribute
// of its span. It is the hash that persisted queries use, and tells requests
// with the same text apart from others without recording the text.
func WithDocumentHash() Option {
	return func(c *config) { c.documentHash = true }
}

// WithOperationSignature records the graphql.OperationSignature of each
// operation in the graphql.operation.signature attribute of its span: a text
// that is the same for the requests of one operation whatever their numbers,
// strings, lists and input objects, their aliases, order and layout. Enum
// values and booleans stay, so requests that differ in one of them have
// different signatures. It has the names that the client chose for the
// operation, its variables and its fragments.
func WithOperationSignature() Option {
	return func(c *config) { c.signature = true }
}

// WithFieldSpans adds a span for each field that filter reports true for. A
// nil filter selects the fields to which the application gave a Resolve
// function; those with a BatchResolve have the span of their batch. A field below a list has a span
// for each item, so prefer a filter that selects the fields worth it. It is
// called concurrently, and must not change the ResolveInfo. When it panics, the
// field has no span.
func WithFieldSpans(filter func(*graphql.ResolveInfo) bool) Option {
	if filter == nil {
		filter = hasResolver
	}
	return func(c *config) { c.fields = filter }
}

// WithFieldDepth limits the spans of WithFieldSpans to the fields of the first
// depth levels of the result: with 1, the fields of the operation, with 2
// those of the values they return as well. The items of a list are at the
// level of the list. Zero and negative values mean no limit.
func WithFieldDepth(depth int) Option {
	return func(c *config) { c.fieldDepth = depth }
}

// WithOperationAttributes adds the attributes that attrs returns to the span of
// each operation, such as the client or the tenant of the request, which it
// reads from the context. It is called only for the requests whose span is
// recorded, concurrently for concurrent requests, and when it panics nothing
// is added. What it returns is recorded as it is, except under the keys that
// this package sets, which keep their values. The metrics do not get these
// attributes.
func WithOperationAttributes(attrs func(ctx context.Context, operation graphql.OperationInfo) []attribute.KeyValue) Option {
	return func(c *config) { c.attributes = attrs }
}

// selects calls the filter of WithFieldSpans for a field within the depth of
// WithFieldDepth.
func (c *config) selects(info *graphql.ResolveInfo) bool {
	if c.fieldDepth > 0 {
		depth := 0
		for path := info.Path; path != nil; path = path.Prev {
			if _, index := path.Key.(int); index {
				continue
			}
			if depth++; depth > c.fieldDepth {
				return false
			}
		}
	}
	defer handlePanic("the function of WithFieldSpans")
	return c.fields(info)
}

// operationAttributes calls the function of WithOperationAttributes.
func (c *config) operationAttributes(ctx context.Context, operation graphql.OperationInfo) []attribute.KeyValue {
	defer handlePanic("the function of WithOperationAttributes")
	return c.attributes(ctx, operation)
}

// redacted calls the function of WithDocument.
func (c *config) redacted(document string) string {
	defer handlePanic("the function of WithDocument")
	return c.redact(document)
}

// recordsDocument reports whether something of the text of a request is
// recorded.
func (c *config) recordsDocument() bool {
	return c.document || c.documentHash || c.signature
}

// handlePanic, deferred, reports a panic of function, which is the
// application's, to the error handler of OpenTelemetry, so that it does not
// fail the request. The value of the panic, which may hold the document, is
// left out.
func handlePanic(function string) {
	if r := recover(); r != nil {
		otel.Handle(fmt.Errorf("otelgql: %s panicked with a %T", function, r))
	}
}

func hasResolver(info *graphql.ResolveInfo) bool {
	field := info.FieldDefinition()
	return field.HasResolver() && field.BatchResolve == nil
}
