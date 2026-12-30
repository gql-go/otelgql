// Package otelgql traces and measures the operations of a
// github.com/gql-go/graphql schema with OpenTelemetry.
//
// Add the Extension that New returns to the Extensions of the schema. Each
// operation then has a span, and so has each call of a BatchResolve function
// and each fetch of a Loader. No attribute has
// the values of variables, and what may hold something that a client wrote, the
// text of the document, the messages of errors and the paths of fields, is
// recorded only when an option asks for it.
package otelgql

import (
	"context"
	"time"

	"github.com/gql-go/graphql"
	"github.com/gql-go/graphql/gqlerrors"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of the spans and metrics.
const ScopeName = "github.com/gql-go/otelgql"

// Extension is a graphql.Extension that records spans and metrics. Use New to
// make one. It is safe for concurrent use, and schemas may share it.
type Extension struct {
	config config
	tracer trace.Tracer

	requestDuration metric.Float64Histogram
	eventDuration   metric.Float64Histogram
	batchDuration   metric.Float64Histogram
	batchSize       metric.Int64Histogram
}

var (
	_ graphql.OperationExtension = (*Extension)(nil)
	_ graphql.RejectionExtension = (*Extension)(nil)
	_ graphql.BatchExtension     = (*Extension)(nil)
)

// New returns an Extension that uses the global providers unless opts set
// others. Errors in the creation of the metrics go to the error handler of
// OpenTelemetry.
func New(opts ...Option) *Extension {
	e := &Extension{}
	for _, opt := range opts {
		opt(&e.config)
	}
	if e.config.tracerProvider == nil {
		e.config.tracerProvider = otel.GetTracerProvider()
	}
	if e.config.spanKind == trace.SpanKindUnspecified {
		e.config.spanKind = trace.SpanKindInternal
	}
	if e.config.meterProvider == nil {
		e.config.meterProvider = otel.GetMeterProvider()
	}
	e.tracer = e.config.tracerProvider.Tracer(ScopeName, trace.WithSchemaURL(semconv.SchemaURL))
	meter := e.config.meterProvider.Meter(ScopeName, metric.WithSchemaURL(semconv.SchemaURL))

	duration := func(name, description string) metric.Float64Histogram {
		histogram, err := meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(description),
			metric.WithExplicitBucketBoundaries(0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
		if err != nil {
			otel.Handle(err)
		}
		return histogram
	}
	e.requestDuration = duration(metricRequestDuration, "Duration of GraphQL operations.")
	e.eventDuration = duration(metricEventDuration, "Duration of the execution of GraphQL subscription events.")
	e.batchDuration = duration(metricBatchDuration, "Duration of the calls of batch resolvers and of the fetches of loaders.")

	var err error
	e.batchSize, err = meter.Int64Histogram(metricBatchSize, metric.WithUnit("{item}"),
		metric.WithDescription("Number of calls that a batch resolver, or of keys that a fetch of a loader, receives."),
		metric.WithExplicitBucketBoundaries(1, 2, 5, 10, 20, 50, 100, 200, 500, 1000))
	if err != nil {
		otel.Handle(err)
	}
	return e
}

// The keys of the context values hold the extension, since a schema may have
// more than one, such as to send its spans to two providers.
type (
	requestKey   struct{ e *Extension }
	operationKey struct{ e *Extension }
)

// request is what is known of a request before its execution.
type request struct {
	start    time.Time
	document string

	// taken is set by the execution of the request, so that another one, which
	// a resolver starts with a context derived from this, does not take it.
	taken bool
}

// operation is an execution in progress. It is only read once it is in a
// context.
type operation struct {
	start    time.Time
	span     trace.Span
	attrs    []attribute.KeyValue
	duration metric.Float64Histogram
}

// Name implements graphql.Extension.
func (e *Extension) Name() string { return "otelgql" }

// HasResult implements graphql.Extension: nothing is added to the result.
func (e *Extension) HasResult() bool { return false }

// GetResult implements graphql.Extension.
func (e *Extension) GetResult(context.Context) interface{} { return nil }

// Init implements graphql.Extension.
func (e *Extension) Init(ctx context.Context, p *graphql.Params) context.Context {
	return context.WithValue(ctx, requestKey{e}, &request{start: time.Now(), document: p.RequestString})
}

// ParseDidStart implements graphql.Extension.
func (e *Extension) ParseDidStart(ctx context.Context) (context.Context, graphql.ParseFinishFunc) {
	return ctx, func(err error) {
		if err != nil {
			e.reject(ctx, []gqlerrors.FormattedError{gqlerrors.FormatError(err)}, gqlerrors.KindSyntax)
		}
	}
}

// ValidationDidStart implements graphql.Extension.
func (e *Extension) ValidationDidStart(ctx context.Context) (context.Context, graphql.ValidationFinishFunc) {
	return ctx, func(errs []gqlerrors.FormattedError) {
		if len(errs) > 0 {
			e.reject(ctx, errs, gqlerrors.KindValidation)
		}
	}
}

// OperationRejected implements graphql.RejectionExtension.
func (e *Extension) OperationRejected(ctx context.Context, errs []gqlerrors.FormattedError) {
	e.reject(ctx, errs, gqlerrors.KindOperation)
}

// reject records a request that fails with errs before its execution. The span
// of a request starts once its operation is known, so it has none yet.
func (e *Extension) reject(ctx context.Context, errs []gqlerrors.FormattedError, unknown gqlerrors.Kind) {
	req, ok := ctx.Value(requestKey{e}).(*request)
	if !ok || req.taken {
		// Execute runs no Init, and in a resolver the request is another one.
		req = &request{start: time.Now()}
	}
	elapsed := time.Since(req.start)
	ctx, span := e.tracer.Start(ctx, spanUnknownOperation,
		trace.WithSpanKind(e.config.spanKind), trace.WithTimestamp(req.start), trace.WithAttributes(processingRequest))
	if span.IsRecording() {
		e.recordDocument(span, req.document)
		e.recordErrors(span, errs, unknown)
	}
	span.End()
	e.requestDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(resultErrorType(errs, unknown)))
}

func (e *Extension) recordDocument(span trace.Span, document string) {
	if e.config.document == nil || document == "" {
		return
	}
	if document = e.config.redacted(document); document != "" {
		span.SetAttributes(semconv.GraphQLDocument(document))
	}
}

// OperationDidStart implements graphql.OperationExtension.
func (e *Extension) OperationDidStart(ctx context.Context, info graphql.OperationInfo) (context.Context, graphql.OperationHooks) {
	var (
		start    time.Time
		document string
		kind     = e.config.spanKind
		name     = info.Type
		process  = processingRequest
		duration = e.requestDuration
		typeAttr = semconv.GraphQLOperationTypeKey.String(info.Type)
		attrs    = []attribute.KeyValue{typeAttr}
		options  []trace.SpanStartOption
	)
	req, _ := ctx.Value(requestKey{e}).(*request)
	if req != nil && !req.taken {
		req.taken = true
		start, document = req.start, req.document
	} else {
		start = time.Now()
		if info.Type == "subscription" {
			// The context is that of the subscription, which may last for
			// days: each event has a trace of its own, linked to it. So has
			// one that a transport runs with Execute.
			kind, name, duration, process = trace.SpanKindInternal, spanSubscriptionEvent, e.eventDuration, processingEvent
			options = append(options, trace.WithNewRoot())
			if parent := trace.SpanContextFromContext(ctx); parent.IsValid() {
				options = append(options, trace.WithLinks(trace.Link{SpanContext: parent}))
			}
		}
	}
	metricAttrs := attrs
	if info.Name != "" {
		attrs = append(attrs, semconv.GraphQLOperationName(info.Name))
		if e.config.nameInSpanName {
			name += " " + info.Name
		}
		if e.config.nameInMetrics {
			metricAttrs = attrs
		}
	}
	options = append(options, trace.WithSpanKind(kind), trace.WithTimestamp(start),
		trace.WithAttributes(attrs...), trace.WithAttributes(process))

	ctx, span := e.tracer.Start(ctx, name, options...)
	recording := span.IsRecording()
	if recording && e.config.attributes != nil {
		span.SetAttributes(e.config.operationAttributes(ctx, info)...)
		// Again, so that none of them takes the place of one of these.
		span.SetAttributes(attrs...)
		span.SetAttributes(process)
	}
	if recording && e.config.document != nil {
		if loc := info.Definition.Loc; document == "" && loc != nil && loc.Source != nil {
			document = string(loc.Source.Body)
		}
		e.recordDocument(span, document)
	}
	op := &operation{start: start, span: span, attrs: metricAttrs, duration: duration}
	return context.WithValue(ctx, operationKey{e}, op), graphql.OperationHooks{SkipFields: !recording || e.config.fields == nil}
}

// ExecutionDidStart implements graphql.Extension.
func (e *Extension) ExecutionDidStart(ctx context.Context) (context.Context, graphql.ExecutionFinishFunc) {
	op, ok := ctx.Value(operationKey{e}).(*operation)
	if !ok {
		return ctx, func(*graphql.Result) {}
	}
	return ctx, func(result *graphql.Result) {
		// Before the span ends, which may export it.
		elapsed := time.Since(op.start)
		attrs := op.attrs
		if result != nil && len(result.Errors) > 0 {
			attrs = append(attrs[:len(attrs):len(attrs)], resultErrorType(result.Errors, gqlerrors.KindUnknown))
			if op.span.IsRecording() {
				e.recordErrors(op.span, result.Errors, gqlerrors.KindUnknown)
			}
		}
		op.span.End()
		op.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
	}
}

func noFieldFinish(interface{}, error) {}

// ResolveFieldDidStart implements graphql.Extension.
func (e *Extension) ResolveFieldDidStart(ctx context.Context, info *graphql.ResolveInfo) (context.Context, graphql.ResolveFieldFinishFunc) {
	if e.config.fields == nil || !e.config.selects(info) {
		return ctx, noFieldFinish
	}
	parent := ""
	if info.ParentType != nil {
		parent = info.ParentType.Name()
	}
	coordinate := parent + "." + info.FieldName
	attrs := []attribute.KeyValue{
		processingResolve,
		keyFieldName.String(info.FieldName),
		keyFieldParentType.String(parent),
		keyFieldCoordinate.String(coordinate),
	}
	if e.config.fieldPaths {
		attrs = append(attrs, keyFieldPath.String(pathString(info.Path.AsArray())))
	}
	ctx, span := e.tracer.Start(ctx, coordinate, trace.WithAttributes(attrs...))
	return ctx, func(_ interface{}, err error) {
		switch {
		case !span.IsRecording():
		case err == graphql.ErrFieldDiscarded:
			span.SetAttributes(keyFieldDiscarded.Bool(true))
		case err != nil:
			e.recordFailure(span, err)
		}
		span.End()
	}
}

// BatchDidStart implements graphql.BatchExtension.
func (e *Extension) BatchDidStart(ctx context.Context, info graphql.BatchInfo) (graphql.BatchContextFunc, graphql.BatchFinishFunc) {
	kind := "field"
	if info.Kind == graphql.BatchLoader {
		kind = "loader"
	}
	// The metrics name both kinds alike, and the spans of loaders as the draft
	// of the conventions does.
	attrs := []attribute.KeyValue{keyBatchKind.String(kind)}
	name, nameKey := spanBatch, keyFieldCoordinate
	spanAttrs := make([]attribute.KeyValue, 2, 3)
	if info.Kind == graphql.BatchLoader {
		name, nameKey = spanLoaderBatch, keyLoaderName
		spanAttrs[0], spanAttrs[1] = processingLoader, keyLoaderBatchSize.Int(info.Size)
	} else {
		spanAttrs[0], spanAttrs[1] = processingBatch, keyBatchSize.Int(info.Size)
	}
	if info.Name != "" {
		attrs = append(attrs, keyBatchName.String(info.Name))
		name += " " + info.Name
		spanAttrs = append(spanAttrs, nameKey.String(info.Name))
	}
	start := time.Now()
	ctx, span := e.tracer.Start(ctx, name, trace.WithTimestamp(start), trace.WithAttributes(spanAttrs...))
	withSpan := func(ctx context.Context) context.Context { return trace.ContextWithSpan(ctx, span) }

	return withSpan, func(failed int, err error) {
		elapsed := time.Since(start)
		e.batchSize.Record(ctx, int64(info.Size), metric.WithAttributes(attrs...))
		if err != nil {
			attrs = append(attrs, resolverErrorType(err))
			if span.IsRecording() {
				e.recordFailure(span, err)
				span.SetAttributes(keyBatchFailed.Int(failed))
			}
		}
		span.End()
		e.batchDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
	}
}
