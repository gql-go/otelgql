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
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/gql-go/graphql"
	"github.com/gql-go/graphql/gqlerrors"
	"github.com/gql-go/graphql/language/parser"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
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

	requestActive metric.Int64UpDownCounter

	// spanKind is the option for the kind of the span of an operation.
	spanKind trace.SpanStartOption

	// operations holds the attributes of the metrics of each type of operation,
	// and batches those of each batch.
	operations map[string]*measured
	batches    *batches

	errorCount         metric.Int64Histogram
	processingDuration metric.Float64Histogram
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
	e.requestActive, err = meter.Int64UpDownCounter(metricRequestActive, metric.WithUnit("{request}"),
		metric.WithDescription("Number of GraphQL operations in execution."))
	if err != nil {
		otel.Handle(err)
	}
	e.errorCount, err = meter.Int64Histogram(metricErrorCount, metric.WithUnit("{error}"),
		metric.WithDescription("Number of errors of the GraphQL responses that have some."),
		metric.WithExplicitBucketBoundaries(1, 2, 5, 10, 20, 50, 100))
	if err != nil {
		otel.Handle(err)
	}
	e.processingDuration = duration(metricProcessingDuration, "Duration of the stages of GraphQL requests.")
	e.spanKind = trace.WithSpanKind(e.config.spanKind)
	e.operations = map[string]*measured{}
	for _, operation := range []string{"query", "mutation", "subscription"} {
		e.operations[operation] = newMeasured(true, semconv.GraphQLOperationTypeKey.String(operation))
	}
	e.batches = &batches{seen: map[batchKey]*batch{}}
	return e
}

// internalKind is the option for the kind of the span of a subscription event.
var internalKind = trace.WithSpanKind(trace.SpanKindInternal)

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
	// operation is the name of the operation asked for, which may not exist.
	operation string
	// limits are those that the document was parsed with.
	limits parser.ParseOptions

	// taken is set by the execution of the request, so that another one, which
	// a resolver starts with a context derived from this, does not take it.
	taken bool

	// The times of the stages, with WithPhases. The spans and measurements are
	// made once the span of the request exists, which is after both.
	parsing, parsed, validating, validated time.Time
}

// operation is an execution in progress. It is only read once it is in a
// context.
type operation struct {
	start    time.Time
	span     trace.Span
	attrs    []attribute.KeyValue
	duration metric.Float64Histogram
	// measured has the attributes of attrs made once, or is nil when they have
	// the name of the operation.
	measured *measured

	// active holds the attributes of the request counted in requestActive, or
	// is nil for what is not counted.
	active []metric.AddOption
	// staged tells that the duration of the execution is recorded, as a stage.
	staged bool
}

// Name implements graphql.Extension.
func (e *Extension) Name() string { return "otelgql" }

// HasResult implements graphql.Extension: nothing is added to the result.
func (e *Extension) HasResult() bool { return false }

// GetResult implements graphql.Extension.
func (e *Extension) GetResult(context.Context) interface{} { return nil }

// Init implements graphql.Extension.
func (e *Extension) Init(ctx context.Context, p *graphql.Params) context.Context {
	return context.WithValue(ctx, requestKey{e}, &request{start: time.Now(), document: p.RequestString, operation: p.OperationName, limits: p.ParseOptions})
}

// ParseDidStart implements graphql.Extension.
func (e *Extension) ParseDidStart(ctx context.Context) (context.Context, graphql.ParseFinishFunc) {
	req := e.phasesOf(ctx)
	if req != nil {
		req.parsing = time.Now()
	}
	return ctx, func(err error) {
		if req != nil {
			req.parsed = time.Now()
		}
		if err != nil {
			e.reject(ctx, []gqlerrors.FormattedError{gqlerrors.FormatError(err)}, gqlerrors.KindSyntax)
		}
	}
}

// ValidationDidStart implements graphql.Extension.
func (e *Extension) ValidationDidStart(ctx context.Context) (context.Context, graphql.ValidationFinishFunc) {
	req := e.phasesOf(ctx)
	if req != nil {
		req.validating = time.Now()
	}
	return ctx, func(errs []gqlerrors.FormattedError) {
		if req != nil {
			req.validated = time.Now()
		}
		if len(errs) > 0 {
			e.reject(ctx, errs, gqlerrors.KindValidation)
		}
	}
}

// phasesOf returns the request of ctx when its stages are recorded.
func (e *Extension) phasesOf(ctx context.Context) *request {
	if !e.config.phases {
		return nil
	}
	req, _ := ctx.Value(requestKey{e}).(*request)
	if req == nil || req.taken {
		// Taken by an execution: these are the stages of another request.
		return nil
	}
	return req
}

// recordPhases records the parsing and the validation of req, below the span of
// ctx, which is that of the request. failed is the kind of the errors that
// stopped the request in one of them, if any.
func (e *Extension) recordPhases(ctx context.Context, req *request, cached bool, failed gqlerrors.Kind) {
	if !e.config.phases {
		return
	}
	recording := trace.SpanFromContext(ctx).IsRecording()
	for _, phase := range [2]struct {
		name       string
		process    attribute.KeyValue
		start, end time.Time
		fails      gqlerrors.Kind
	}{
		{spanParsing, processingParse, req.parsing, req.parsed, gqlerrors.KindSyntax},
		{spanValidation, processingValidate, req.validating, req.validated, gqlerrors.KindValidation},
	} {
		if phase.start.IsZero() || phase.end.IsZero() {
			continue
		}
		attrs := make([]attribute.KeyValue, 1, 3)
		attrs[0] = phase.process
		if cached {
			attrs = append(attrs, keyPlanCached.Bool(true))
		}
		if recording {
			_, span := e.tracer.Start(ctx, phase.name, trace.WithTimestamp(phase.start), trace.WithAttributes(attrs...))
			if failed == phase.fails {
				span.SetStatus(codes.Error, "")
				span.SetAttributes(typeOf(rankOf(failed)))
			}
			span.End(trace.WithTimestamp(phase.end))
		}
		if failed == phase.fails {
			attrs = append(attrs, typeOf(rankOf(failed)))
		}
		e.processingDuration.Record(ctx, phase.end.Sub(phase.start).Seconds(), metric.WithAttributes(attrs...))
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
		// The operation is known unless looking for it is what failed.
		e.recordDocument(span, req.document, req.operation, unknown == gqlerrors.KindValidation, unknown, req.limits)
		e.recordErrors(span, errs, unknown)
	}
	e.recordPhases(ctx, req, false, unknown)
	span.End()
	e.requestDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(resultErrorType(errs, unknown)))
	e.errorCount.Record(ctx, int64(len(errs)))
}

// recordDocument records what the options ask of the text of a request, which
// parsed with limits unless failed is the kind of a syntax error, and for the
// operation named operation when known is set.
func (e *Extension) recordDocument(span trace.Span, text, operation string, known bool, failed gqlerrors.Kind, limits parser.ParseOptions) {
	if text == "" {
		return
	}
	if e.config.documentHash {
		sum := sha256.Sum256([]byte(text))
		span.SetAttributes(keyDocumentHash.String("sha256:" + hex.EncodeToString(sum[:])))
	}
	if e.config.document && e.config.redact != nil {
		if redacted := e.config.redacted(text); redacted != "" {
			span.SetAttributes(semconv.GraphQLDocument(redacted))
		}
	}
	redacts := e.config.document && e.config.redact == nil
	signs := e.config.signature && known
	// What the parser of the request refused is not parsed again, with other
	// limits.
	if failed == gqlerrors.KindSyntax || !redacts && !signs {
		return
	}
	// Parsed again, since the hooks give the operation and not its document.
	doc, err := parser.Parse(parser.ParseParams{Source: text, Options: limits})
	if err != nil {
		return
	}
	if redacts {
		if redacted := graphql.RedactLiterals(doc); redacted != "" {
			span.SetAttributes(semconv.GraphQLDocument(redacted))
		}
	}
	if signs {
		if signature, err := graphql.OperationSignature(doc, operation); err == nil {
			span.SetAttributes(keyOperationSignature.String(signature))
		}
	}
}

// OperationDidStart implements graphql.OperationExtension.
func (e *Extension) OperationDidStart(ctx context.Context, info graphql.OperationInfo) (context.Context, graphql.OperationHooks) {
	var (
		start    time.Time
		document string
		limits   parser.ParseOptions
		kind     = e.spanKind
		name     = info.Type
		process  = processingRequest
		duration = e.requestDuration
		measured = e.operations[info.Type]
		// With room for the name and for what the span is.
		attrs   = make([]attribute.KeyValue, 1, 3)
		options = make([]trace.SpanStartOption, 0, 6)
	)
	attrs[0] = semconv.GraphQLOperationTypeKey.String(info.Type)
	req, _ := ctx.Value(requestKey{e}).(*request)
	if req != nil && !req.taken {
		req.taken = true
		start, document, limits = req.start, req.document, req.limits
	} else {
		req = nil
		start = time.Now()
		if info.Type == "subscription" {
			// The context is that of the subscription, which may last for
			// days: each event has a trace of its own, linked to it. So has
			// one that a transport runs with Execute.
			kind, name, duration, process = internalKind, spanSubscriptionEvent, e.eventDuration, processingEvent
			options = append(options, trace.WithNewRoot())
			if parent := trace.SpanContextFromContext(ctx); parent.IsValid() {
				options = append(options, trace.WithLinks(trace.Link{SpanContext: parent}))
			}
		}
	}
	metricAttrs := attrs[:1:1]
	if info.Name != "" {
		attrs = append(attrs, semconv.GraphQLOperationName(info.Name))
		if e.config.nameInSpanName {
			name += " " + info.Name
		}
		if e.config.nameInMetrics {
			metricAttrs, measured = attrs[:2:2], nil
		}
	}
	attrs = append(attrs, process)
	options = append(options, kind, trace.WithTimestamp(start), trace.WithAttributes(attrs...))

	ctx, span := e.tracer.Start(ctx, name, options...)
	recording := span.IsRecording()
	if recording && e.config.attributes != nil {
		span.SetAttributes(e.config.operationAttributes(ctx, info)...)
		// Again, so that none of them takes the place of one of these.
		span.SetAttributes(attrs...)
	}
	if recording && e.config.recordsDocument() {
		if loc := info.Definition.Loc; document == "" && loc != nil && loc.Source != nil {
			document = string(loc.Source.Body)
		}
		e.recordDocument(span, document, info.Name, true, gqlerrors.KindUnknown, limits)
	}
	op := &operation{start: start, span: span, attrs: metricAttrs, duration: duration, measured: measured}
	if req != nil {
		e.recordPhases(ctx, req, info.PlanCached, gqlerrors.KindUnknown)
	}
	if process == processingRequest {
		if counted := e.operations[info.Type]; counted != nil {
			op.active = counted.counted
		}
		if e.config.phases {
			op.staged = true
		}
	}
	return context.WithValue(ctx, operationKey{e}, op), graphql.OperationHooks{SkipFields: !recording || e.config.fields == nil}
}

// ExecutionDidStart implements graphql.Extension.
func (e *Extension) ExecutionDidStart(ctx context.Context) (context.Context, graphql.ExecutionFinishFunc) {
	op, ok := ctx.Value(operationKey{e}).(*operation)
	if !ok {
		return ctx, func(*graphql.Result) {}
	}
	// Counted here, where the function that counts it out is returned.
	if op.active != nil {
		e.requestActive.Add(ctx, 1, op.active...)
	}
	// From here, so that the start hooks of other extensions are not part of it.
	var executing time.Time
	if op.staged {
		executing = time.Now()
	}
	return ctx, func(result *graphql.Result) {
		// Before the span ends, which may export it.
		now := time.Now()
		// First, since ending the span may take as long as exporting it.
		if op.active != nil {
			e.requestActive.Add(ctx, -1, op.active...)
		}
		elapsed := now.Sub(op.start)
		failed := result != nil && len(result.Errors) > 0
		// The attributes made once, unless they have the name of the operation.
		var counted, timed []metric.RecordOption
		if op.measured != nil {
			counted, timed = op.measured.ok, op.measured.ok
		} else {
			counted = []metric.RecordOption{metric.WithAttributes(op.attrs...)}
			timed = counted
		}
		if failed {
			e.errorCount.Record(ctx, int64(len(result.Errors)), counted...)
			rank := resultErrorRank(result.Errors, gqlerrors.KindUnknown)
			if op.measured != nil {
				timed = op.measured.failure(rank)
			} else {
				with := append(op.attrs[:len(op.attrs):len(op.attrs)], typeOf(rank))
				timed = []metric.RecordOption{metric.WithAttributes(with...)}
			}
			if op.span.IsRecording() {
				e.recordErrors(op.span, result.Errors, gqlerrors.KindUnknown)
			}
		}
		op.span.End()
		op.duration.Record(ctx, elapsed.Seconds(), timed...)
		if op.staged {
			stage := []attribute.KeyValue{processingExecute}
			if failed {
				stage = append(stage, resultErrorType(result.Errors, gqlerrors.KindUnknown))
			}
			e.processingDuration.Record(ctx, now.Sub(executing).Seconds(), metric.WithAttributes(stage...))
		}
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
	b := e.batches.of(info)
	// The attributes are set once the span is known to be recorded, so a
	// sampler does not see them: it has the name of the span.
	ctx, span := e.tracer.Start(ctx, b.span)
	// After the sampler, as the start of the span is.
	start := time.Now()
	if span.IsRecording() {
		if b.name != "" {
			span.SetAttributes(b.process, b.size.Int(info.Size), b.nameKey.String(b.name))
		} else {
			span.SetAttributes(b.process, b.size.Int(info.Size))
		}
	}
	withSpan := func(ctx context.Context) context.Context { return trace.ContextWithSpan(ctx, span) }

	return withSpan, func(failed int, err error) {
		elapsed := time.Since(start)
		e.batchSize.Record(ctx, int64(info.Size), b.measured.ok...)
		timed := b.measured.ok
		if err != nil {
			timed = b.measured.failure(resolverErrorRank(err))
			if span.IsRecording() {
				e.recordFailure(span, err)
				span.SetAttributes(keyBatchFailed.Int(failed))
			}
		}
		span.End()
		e.batchDuration.Record(ctx, elapsed.Seconds(), timed...)
	}
}
