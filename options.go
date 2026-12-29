package otelgql

import (
	"github.com/gql-go/graphql"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type config struct {
	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider

	nameInSpanName bool
	nameInMetrics  bool
	errorMessages  bool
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
// recorded as it was before any ErrorPresenter of the application.
func WithErrorMessages() Option {
	return func(c *config) { c.errorMessages = true }
}

// WithDocument records the text of the request, which may hold values that the
// client wrote in it, as the graphql.document attribute of its span. redact
// returns the text to record, and an empty one is left out; a nil redact
// records the text as it is. It is called for sampled requests only,
// concurrently for concurrent requests.
func WithDocument(redact func(document string) string) Option {
	return func(c *config) {
		if redact == nil {
			redact = func(document string) string { return document }
		}
		c.document = redact
	}
}

// WithFieldSpans adds a span for each field that filter reports true for. A
// nil filter selects the fields with a Resolve function; those with a
// BatchResolve have the span of their batch. A field below a list has a span
// for each item, so prefer a filter that selects the fields worth it. It is
// called concurrently, and must not change the ResolveInfo.
func WithFieldSpans(filter func(*graphql.ResolveInfo) bool) Option {
	return func(c *config) {
		if filter == nil {
			filter = hasResolver
		}
		c.fields = filter
	}
}

func hasResolver(info *graphql.ResolveInfo) bool {
	field := info.FieldDefinition()
	return field != nil && field.Resolve != nil
}
