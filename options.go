package otelgql

import (
	"fmt"

	"github.com/gql-go/graphql"
	"go.opentelemetry.io/otel"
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
	fieldPaths     bool
	document       func(string) string
	fields         func(*graphql.ResolveInfo) bool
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
// metrics of operations. Clients choose the names, and each one makes a new
// series, so use it only when the operations are known.
func WithOperationNameInMetrics() Option {
	return func(c *config) { c.nameInMetrics = true }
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

// WithDocument records the text of the request, which may hold values that the
// client wrote in it, as the graphql.document attribute of its span. redact
// returns the text to record, and an empty one is left out; a nil redact
// records the text as it is. It is called for sampled requests only,
// concurrently for concurrent requests. When it panics, the text is left out.
func WithDocument(redact func(document string) string) Option {
	if redact == nil {
		redact = func(document string) string { return document }
	}
	return func(c *config) { c.document = redact }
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

// selects calls the filter of WithFieldSpans.
func (c *config) selects(info *graphql.ResolveInfo) bool {
	defer handlePanic("the function of WithFieldSpans")
	return c.fields(info)
}

// redacted calls the function of WithDocument.
func (c *config) redacted(document string) string {
	defer handlePanic("the function of WithDocument")
	return c.document(document)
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
