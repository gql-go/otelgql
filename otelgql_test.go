package otelgql_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gql-go/graphql"
	"github.com/gql-go/graphql/language/ast"
	"github.com/gql-go/graphql/language/parser"
	"github.com/gql-go/otelgql"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const secret = "s3cret"

// telemetry collects what an extension records.
type telemetry struct {
	t      testing.TB
	spans  *tracetest.SpanRecorder
	tracer *sdktrace.TracerProvider
	reader *sdkmetric.ManualReader
	schema graphql.Schema
}

func newTelemetry(t testing.TB, sampler sdktrace.Sampler, opts ...otelgql.Option) *telemetry {
	t.Helper()
	tel := &telemetry{t: t, spans: tracetest.NewSpanRecorder(), reader: sdkmetric.NewManualReader()}
	tel.tracer = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(tel.spans), sdktrace.WithSampler(sampler))
	opts = append([]otelgql.Option{
		otelgql.WithTracerProvider(tel.tracer),
		otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader))),
	}, opts...)
	tel.schema = newSchema(t, otelgql.New(opts...))
	return tel
}

func (tel *telemetry) do(query string, change ...func(*graphql.Params)) *graphql.Result {
	p := graphql.Params{Schema: tel.schema, RequestString: query, Context: context.Background()}
	for _, c := range change {
		c(&p)
	}
	return graphql.Do(p)
}

// span returns the only ended span with the name.
func (tel *telemetry) span(name string) sdktrace.ReadOnlySpan {
	tel.t.Helper()
	var found []sdktrace.ReadOnlySpan
	for _, span := range tel.spans.Ended() {
		if span.Name() == name {
			found = append(found, span)
		}
	}
	if len(found) != 1 {
		tel.t.Fatalf("%d spans named %q, want 1; all: %v", len(found), name, tel.names())
	}
	return found[0]
}

func (tel *telemetry) names() []string {
	names := []string{}
	for _, span := range tel.spans.Ended() {
		names = append(names, span.Name())
	}
	slices.Sort(names)
	return names
}

func (tel *telemetry) expectNames(want ...string) {
	tel.t.Helper()
	if got := tel.names(); !slices.Equal(got, want) {
		tel.t.Errorf("spans %q, want %q", got, want)
	}
	if started, ended := len(tel.spans.Started()), len(tel.spans.Ended()); started != ended {
		tel.t.Errorf("%d spans started and %d ended", started, ended)
	}
}

// points returns the data points of a metric as "count attributes".
func (tel *telemetry) points(name string) []string {
	tel.t.Helper()
	var data metricdata.ResourceMetrics
	if err := tel.reader.Collect(context.Background(), &data); err != nil {
		tel.t.Fatal(err)
	}
	points := []string{}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					points = append(points, fmt.Sprint(p.Count, " ", encode(p.Attributes)))
				}
			case metricdata.Histogram[int64]:
				for _, p := range d.DataPoints {
					points = append(points, fmt.Sprint(p.Count, " sum=", p.Sum, " ", encode(p.Attributes)))
				}
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					points = append(points, fmt.Sprint(p.Value, " ", encode(p.Attributes)))
				}
			}
		}
	}
	slices.Sort(points)
	return points
}

// sum returns the value of a counter.
func (tel *telemetry) sum(name string) int64 {
	tel.t.Helper()
	var data metricdata.ResourceMetrics
	if err := tel.reader.Collect(context.Background(), &data); err != nil {
		tel.t.Fatal(err)
	}
	total := int64(0)
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if d, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == name {
				for _, p := range d.DataPoints {
					total += p.Value
				}
			}
		}
	}
	return total
}

// seconds returns the sum of a metric of durations.
func (tel *telemetry) seconds(name string) float64 {
	tel.t.Helper()
	var data metricdata.ResourceMetrics
	if err := tel.reader.Collect(context.Background(), &data); err != nil {
		tel.t.Fatal(err)
	}
	sum := 0.0
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if d, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == name {
				for _, p := range d.DataPoints {
					sum += p.Sum
				}
			}
		}
	}
	return sum
}

func (tel *telemetry) expectPoints(name string, want ...string) {
	tel.t.Helper()
	if got := tel.points(name); !slices.Equal(got, want) {
		tel.t.Errorf("%s: %q, want %q", name, got, want)
	}
}

func encode(set attribute.Set) string { return set.Encoded(attribute.DefaultEncoder()) }

func attrs(span sdktrace.ReadOnlySpan) string { return encode(attribute.NewSet(span.Attributes()...)) }

func expectAttrs(t *testing.T, span sdktrace.ReadOnlySpan, want string) {
	t.Helper()
	if got := attrs(span); got != want {
		t.Errorf("attributes of %q:\n got %s\nwant %s", span.Name(), got, want)
	}
}

type user struct {
	ID int `json:"id"`
}

// newSchema has a field for each behaviour the extension observes.
func newSchema(t testing.TB, ext ...graphql.Extension) graphql.Schema {
	t.Helper()
	loader := graphql.NewLoaderWithConfig(func(ctx context.Context, keys []int) []graphql.LoaderResult[string] {
		inner(ctx, "fetch")
		out := make([]graphql.LoaderResult[string], len(keys))
		for i, key := range keys {
			out[i].Value = fmt.Sprint("team ", key)
			if key == 3 {
				out[i].Err = errors.New("no team for " + secret)
			}
		}
		return out
	}, graphql.LoaderConfig{Name: "teams"})
	userType := graphql.NewObject(graphql.ObjectConfig{Name: "User", Fields: graphql.Fields{
		"id": {Type: graphql.Int},
		"posts": {Type: graphql.Int, BatchResolve: func(calls []graphql.ResolveParams) []graphql.BatchResult {
			inner(calls[0].Context, "posts")
			out := make([]graphql.BatchResult, len(calls))
			for i := range calls {
				out[i].Value = i
			}
			return out
		}},
		"broken": {Type: graphql.Int, BatchResolve: func([]graphql.ResolveParams) []graphql.BatchResult {
			panic(secret)
		}},
		"team": {Type: graphql.String, Resolve: func(p graphql.ResolveParams) (interface{}, error) {
			return loader.Load(p, p.Source.(user).ID)
		}},
	}})
	argument := graphql.FieldConfigArgument{"in": {Type: graphql.Int}}
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"hello": {Type: graphql.String, Args: argument, Resolve: func(p graphql.ResolveParams) (interface{}, error) {
			inner(p.Context, "hello")
			return "world", nil
		}},
		"plain": {Type: graphql.String},
		"fail": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return nil, errors.New("failed with " + secret)
		}},
		"panics": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			panic(secret)
		}},
		"required": {Type: graphql.NewNonNull(graphql.String), Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return nil, nil
		}},
		"users": {Type: graphql.NewList(userType), Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return []user{{1}, {2}, {3}}, nil
		}},
		"nested": {Type: graphql.String, Resolve: func(p graphql.ResolveParams) (interface{}, error) {
			document, err := parser.Parse(parser.ParseParams{Source: "query Inner { hello }"})
			if err != nil {
				return nil, err
			}
			result := graphql.Execute(graphql.ExecuteParams{Schema: p.Info.Schema, AST: document, Context: p.Context})
			if result.HasErrors() {
				return nil, result.Errors[0]
			}
			return "done", nil
		}},
	}})
	subscription := graphql.NewObject(graphql.ObjectConfig{Name: "Subscription", Fields: graphql.Fields{
		"tick": {
			Type:    graphql.Int,
			Resolve: func(p graphql.ResolveParams) (interface{}, error) { return p.Source, nil },
			Subscribe: func(graphql.ResolveParams) (interface{}, error) {
				events := make(chan interface{}, 2)
				events <- 1
				events <- 2
				close(events)
				return events, nil
			},
		},
	}})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Subscription: subscription, Extensions: ext})
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// inner starts a span with the context of a resolver, as a database client does.
func inner(ctx context.Context, name string) {
	_, span := trace.SpanFromContext(ctx).TracerProvider().Tracer("inner").Start(ctx, "inner "+name)
	span.End()
}

func expectChild(t *testing.T, child, parent sdktrace.ReadOnlySpan) {
	t.Helper()
	if child.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("the parent of %q is not %q", child.Name(), parent.Name())
	}
}

func TestOperation(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	ctx, server := tel.tracer.Tracer("http").Start(context.Background(), "POST /graphql")
	result := tel.do("query Get($in: Int) { hello(in: $in) }", func(p *graphql.Params) {
		p.Context, p.VariableValues = ctx, map[string]interface{}{"in": 1}
	})
	server.End()
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	tel.expectNames("POST /graphql", "inner hello", "query")
	span := tel.span("query")
	expectChild(t, span, tel.span("POST /graphql"))
	expectChild(t, tel.span("inner hello"), span)
	expectAttrs(t, span, "graphql.operation.name=Get,graphql.operation.type=query,graphql.processing.type=request")
	if span.SpanKind() != trace.SpanKindInternal || span.Status().Code != codes.Unset {
		t.Errorf("kind %v, status %v", span.SpanKind(), span.Status())
	}
	tel.expectPoints("graphql.server.request.duration", "1 graphql.operation.type=query")
}

func TestActiveRequests(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	during := make(chan []string, 8)
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"count": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			during <- tel.points("graphql.server.request.active")
			return nil, errors.New("failed")
		}},
		"ok": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) { return "ok", nil }},
	}})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: []graphql.Extension{
		otelgql.New(otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader)))),
	}})
	if err != nil {
		t.Fatal(err)
	}
	tel.do("query Named { count }", func(p *graphql.Params) { p.Schema = schema })
	tel.do("{ missing }", func(p *graphql.Params) { p.Schema = schema })
	// One series, of the type of the operation and without its name.
	select {
	case got := <-during:
		if want := []string{"1 graphql.operation.type=query"}; !slices.Equal(got, want) {
			t.Errorf("active during the request: %q, want %q", got, want)
		}
	default:
		t.Fatal("the resolver did not run")
	}
	tel.expectPoints("graphql.server.request.active", "0 graphql.operation.type=query")
	// Only the responses with errors, with how many each had.
	tel.do("query NamedFailure { count a: count }", func(p *graphql.Params) { p.Schema = schema })
	if result := tel.do("query Named { ok }", func(p *graphql.Params) { p.Schema = schema }); result.HasErrors() {
		t.Fatal(result.Errors)
	}
	tel.expectPoints("graphql.server.response.error_count", "1 sum=1 ", "2 sum=3 graphql.operation.type=query")
}

// activeAtEnd is a span processor that reads a counter when a span ends.
type activeAtEnd struct {
	sdktrace.SpanProcessor
	read func() int64
	seen *[]int64
}

func (p activeAtEnd) OnEnd(sdktrace.ReadOnlySpan) { *p.seen = append(*p.seen, p.read()) }

// A request is counted out before its span ends, which may take as long as
// exporting it.
func TestActiveRequests_BeforeTheSpanEnds(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	var seen []int64
	tel.tracer.RegisterSpanProcessor(activeAtEnd{tracetest.NewSpanRecorder(), func() int64 { return tel.sum("graphql.server.request.active") }, &seen})
	schema := newSchema(t, otelgql.New(otelgql.WithTracerProvider(tel.tracer),
		otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader)))))
	tel.do("{ plain }", func(p *graphql.Params) { p.Schema = schema })
	if want := []int64{0}; !slices.Equal(seen, want) {
		t.Errorf("active when the span ended: %v, want %v", seen, want)
	}
}

// A request is counted as active by the hook that returns the function that
// counts it out, so that one whose execution never starts is not left counted.
func TestActiveRequests_Balance(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	ext := otelgql.New(otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader))))
	info := graphql.OperationInfo{Type: "query", Definition: &ast.OperationDefinition{}}
	ctx, _ := ext.OperationDidStart(context.Background(), info)
	if got := tel.sum("graphql.server.request.active"); got != 0 {
		t.Errorf("%d active before the execution starts, want 0", got)
	}
	_, finish := ext.ExecutionDidStart(ctx)
	if got := tel.sum("graphql.server.request.active"); got != 1 {
		t.Errorf("%d active during the execution, want 1", got)
	}
	finish(&graphql.Result{})
	if got := tel.sum("graphql.server.request.active"); got != 0 {
		t.Errorf("%d active after the execution, want 0", got)
	}
}

// The stages of a request made by a resolver with the context of another one,
// without Init, are not written to the request around it.
func TestPhases_ContextOfATakenRequest(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	ext := otelgql.New(otelgql.WithPhases(), otelgql.WithTracerProvider(tel.tracer),
		otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader))))
	ctx := ext.Init(context.Background(), &graphql.Params{})
	ctx, _ = ext.OperationDidStart(ctx, graphql.OperationInfo{Type: "query", Definition: &ast.OperationDefinition{}})
	ctx, finish := ext.ExecutionDidStart(ctx)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, parsed := ext.ParseDidStart(ctx)
			parsed(nil)
			_, validated := ext.ValidationDidStart(ctx)
			validated(nil)
		})
	}
	wg.Wait()
	finish(&graphql.Result{})
	// Only the execution of the request that took it.
	tel.expectPoints("graphql.server.processing.duration", "1 graphql.processing.type=execute")
	tel.expectNames("query")
}

func TestPhases(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithPhases())
	cache := graphql.NewPlanCache(graphql.PlanCacheOptions{})
	cached := func(p *graphql.Params) { p.PlanCache = cache }
	tel.do("{ plain }", cached)
	tel.expectNames("GraphQL Document Parsing", "GraphQL Document Validation", "query")
	request := tel.span("query")
	for _, name := range []string{"GraphQL Document Parsing", "GraphQL Document Validation"} {
		span := tel.span(name)
		expectChild(t, span, request)
		if span.StartTime().Before(request.StartTime()) || span.EndTime().After(request.EndTime()) || span.EndTime().Before(span.StartTime()) {
			t.Errorf("%s runs from %v to %v, outside the request", name, span.StartTime(), span.EndTime())
		}
	}
	expectAttrs(t, tel.span("GraphQL Document Parsing"), "graphql.processing.type=parse")
	if parse, validation := tel.span("GraphQL Document Parsing"), tel.span("GraphQL Document Validation"); validation.StartTime().Before(parse.EndTime()) {
		t.Error("validation starts before the parsing ends")
	}

	// The same request again has its plan from the cache.
	tel.spans.Reset()
	tel.do("{ plain }", cached)
	expectAttrs(t, tel.span("GraphQL Document Validation"), "graphql.plan.cached=true,graphql.processing.type=validate")
	tel.expectPoints("graphql.server.processing.duration",
		"1 graphql.plan.cached=true,graphql.processing.type=parse", "1 graphql.plan.cached=true,graphql.processing.type=validate",
		"1 graphql.processing.type=parse", "1 graphql.processing.type=validate", "2 graphql.processing.type=execute")
}

// The execution is timed from its own hook: what other extensions do between
// the start of the operation and that of the execution is not part of it.
func TestPhases_ExecutionStart(t *testing.T) {
	// With a clock that only the sleep below moves.
	synctest.Test(t, testPhasesExecutionStart)
}

func testPhasesExecutionStart(t *testing.T) {
	const delay = 200 * time.Millisecond
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	ext := otelgql.New(otelgql.WithPhases(), otelgql.WithTracerProvider(tel.tracer),
		otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader))))
	ctx, _ := ext.OperationDidStart(context.Background(), graphql.OperationInfo{Type: "query", Definition: &ast.OperationDefinition{}})
	time.Sleep(delay)
	_, finish := ext.ExecutionDidStart(ctx)
	finish(&graphql.Result{})
	tel.expectPoints("graphql.server.processing.duration", "1 graphql.processing.type=execute")
	if seconds := tel.seconds("graphql.server.processing.duration"); seconds >= delay.Seconds() {
		t.Errorf("the execution took %vs, with the %v before it", seconds, delay)
	}
}

func TestPhasesOfFailures(t *testing.T) {
	for query, want := range map[string]struct {
		spans  []string
		failed string
		points []string
	}{
		"{": {[]string{"GraphQL Document Parsing", "GraphQL Operation"}, "GraphQL Document Parsing",
			[]string{"1 error.type=syntax,graphql.processing.type=parse"}},
		"{ missing }": {[]string{"GraphQL Document Parsing", "GraphQL Document Validation", "GraphQL Operation"}, "GraphQL Document Validation",
			[]string{"1 error.type=validation,graphql.processing.type=validate", "1 graphql.processing.type=parse"}},
		"{ fail }": {[]string{"GraphQL Document Parsing", "GraphQL Document Validation", "query"}, "",
			[]string{"1 error.type=resolver,graphql.processing.type=execute", "1 graphql.processing.type=parse", "1 graphql.processing.type=validate"}},
	} {
		tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithPhases())
		tel.do(query)
		tel.expectNames(want.spans...)
		for _, span := range tel.spans.Ended() {
			if strings.HasPrefix(span.Name(), "GraphQL Document") && (span.Status().Code == codes.Error) != (span.Name() == want.failed) {
				t.Errorf("%s: status of %q is %v", query, span.Name(), span.Status())
			}
		}
		tel.expectPoints("graphql.server.processing.duration", want.points...)
	}
}

// Without the option, and for a request that is not sampled, the stages have no
// spans; the second still has their durations.
func TestPhasesOffAndUnsampled(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ plain }")
	tel.expectNames("query")
	tel.expectPoints("graphql.server.processing.duration")

	started := &startedSpans{}
	tel = newTelemetry(t, started, otelgql.WithPhases())
	tel.do("{ plain }")
	tel.expectNames()
	if want := []string{"query"}; !slices.Equal(started.names, want) {
		t.Errorf("spans started %q, want %q", started.names, want)
	}
	tel.expectPoints("graphql.server.processing.duration",
		"1 graphql.processing.type=execute", "1 graphql.processing.type=parse", "1 graphql.processing.type=validate")
}

func TestSpanKind(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithSpanKind(trace.SpanKindServer))
	tel.do("{ plain }")
	tel.do("{ missing }")
	for range graphql.Subscribe(graphql.Params{Schema: tel.schema, RequestString: "subscription { tick }"}) {
	}
	want := map[string]trace.SpanKind{
		"query":                      trace.SpanKindServer,
		"GraphQL Operation":          trace.SpanKindServer,
		"GraphQL Subscription Event": trace.SpanKindInternal,
	}
	for _, span := range tel.spans.Ended() {
		if span.SpanKind() != want[span.Name()] {
			t.Errorf("%s: kind %v, want %v", span.Name(), span.SpanKind(), want[span.Name()])
		}
	}
	tel.expectNames("GraphQL Operation", "GraphQL Subscription Event", "GraphQL Subscription Event", "query")

	tel = newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ missing }")
	if kind := tel.span("GraphQL Operation").SpanKind(); kind != trace.SpanKindInternal {
		t.Errorf("kind %v by default", kind)
	}
}

func TestOperationName(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithOperationNameInSpanName(), otelgql.WithOperationNameInMetrics())
	tel.do("query Get { plain }")
	tel.do("{ plain }")
	tel.do("query Fail { fail }")
	tel.do("{ fail }")
	tel.expectNames("query", "query", "query Fail", "query Get")
	tel.expectPoints("graphql.server.request.duration",
		"1 error.type=resolver,graphql.operation.name=Fail,graphql.operation.type=query",
		"1 error.type=resolver,graphql.operation.type=query",
		"1 graphql.operation.name=Get,graphql.operation.type=query", "1 graphql.operation.type=query")
	tel.expectPoints("graphql.server.response.error_count",
		"1 sum=1 graphql.operation.name=Fail,graphql.operation.type=query", "1 sum=1 graphql.operation.type=query")
}

func TestErrors(t *testing.T) {
	for name, test := range map[string]struct {
		query     string
		variables map[string]interface{}
		cancelled bool
		span      string
		attrs     string
		point     string
	}{
		"syntax": {query: `{ hello(in: "` + secret + `" }`, span: "GraphQL Operation",
			attrs: "error.type=syntax,graphql.error.count=1,graphql.processing.type=request", point: "error.type=syntax"},
		"validation": {query: `{ hello(in: "` + secret + `") }`, span: "GraphQL Operation",
			attrs: "error.type=validation,graphql.error.count=1,graphql.processing.type=request", point: "error.type=validation"},
		"variables": {query: "query($in: Int) { hello(in: $in) }", variables: map[string]interface{}{"in": secret}, span: "query",
			attrs: "error.type=variables,graphql.error.count=1,graphql.operation.type=query,graphql.processing.type=request",
			point: "error.type=variables,graphql.operation.type=query"},
		"resolver": {query: "{ plain fail }", span: "query",
			attrs: "error.type=resolver,graphql.error.count=1,graphql.operation.type=query,graphql.processing.type=request",
			point: "error.type=resolver,graphql.operation.type=query"},
		"panic": {query: "{ fail panics }", span: "query",
			attrs: "error.type=panic,graphql.error.count=2,graphql.operation.type=query,graphql.processing.type=request",
			point: "error.type=panic,graphql.operation.type=query"},
		"execution": {query: "{ required }", span: "query",
			attrs: "error.type=execution,graphql.error.count=1,graphql.operation.type=query,graphql.processing.type=request",
			point: "error.type=execution,graphql.operation.type=query"},
		"context": {query: "{ plain }", cancelled: true, span: "query",
			attrs: "error.type=context,graphql.error.count=1,graphql.operation.type=query,graphql.processing.type=request",
			point: "error.type=context,graphql.operation.type=query"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, cached := range []bool{false, true} {
				tel := newTelemetry(t, sdktrace.AlwaysSample())
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if test.cancelled {
					cancel()
				}
				cache := graphql.NewPlanCache(graphql.PlanCacheOptions{})
				request := func(p *graphql.Params) {
					p.Context, p.VariableValues = ctx, test.variables
					if cached {
						p.PlanCache = cache
					}
				}
				point := "1 " + test.point
				if cached {
					// The request below is served from the cache.
					tel.do(test.query, request)
					tel.spans.Reset()
					point = "2 " + test.point
				}
				result := tel.do(test.query, request)
				if !result.HasErrors() {
					t.Fatal("no errors")
				}
				tel.expectNames(test.span)
				span := tel.span(test.span)
				expectAttrs(t, span, test.attrs)
				if span.Status() != (sdktrace.Status{Code: codes.Error}) {
					t.Errorf("status %v", span.Status())
				}
				if len(span.Events()) != len(result.Errors) {
					t.Errorf("%d events for %d errors", len(span.Events()), len(result.Errors))
				}
				if recorded := fmt.Sprint(span.Events(), span.Attributes()); strings.Contains(recorded, secret) {
					t.Errorf("a value was recorded: %s", recorded)
				}
				tel.expectPoints("graphql.server.request.duration", point)
			}
		})
	}
}

func TestErrorEvents(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithErrorMessages(), otelgql.WithFieldPaths())
	tel.do("{ users { team } }")
	events := tel.span("query").Events()
	if len(events) != 1 {
		t.Fatalf("%d events, want 1", len(events))
	}
	want := "error.type=resolver,graphql.error.message=no team for s3cret,graphql.field.name=team,graphql.field.path=users[2].team"
	if got := encode(attribute.NewSet(events[0].Attributes...)); got != want {
		t.Errorf("event %q, want %q", got, want)
	}

	var query strings.Builder
	for i := range 40 {
		fmt.Fprintf(&query, "a%d: fail ", i)
	}
	tel = newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ " + query.String() + "}")
	if events := tel.span("query").Events(); len(events) != 10 {
		t.Errorf("%d events for 40 errors, want 10", len(events))
	}
	if got := attrs(tel.span("query")); !strings.Contains(got, "graphql.error.count=40") {
		t.Errorf("attributes %s", got)
	}
}

func TestRejectedOperation(t *testing.T) {
	query := "query A { plain } query B { plain }"
	check := func(t *testing.T, tel *telemetry, result *graphql.Result) {
		t.Helper()
		if len(result.Errors) != 1 {
			t.Fatalf("errors %v, want 1", result.Errors)
		}
		tel.expectNames("GraphQL Operation")
		span := tel.span("GraphQL Operation")
		expectAttrs(t, span, "error.type=operation,graphql.error.count=1,graphql.processing.type=request")
		if span.Status() != (sdktrace.Status{Code: codes.Error}) || len(span.Events()) != 1 {
			t.Errorf("status %v, %d events, want an error with 1", span.Status(), len(span.Events()))
		}
		// The message of the error quotes the name.
		if recorded := fmt.Sprint(span.Events(), span.Attributes()); strings.Contains(recorded, secret) {
			t.Errorf("the operation name was recorded: %s", recorded)
		}
		tel.expectPoints("graphql.server.request.duration", "1 error.type=operation")
	}
	t.Run("Do", func(t *testing.T) {
		tel := newTelemetry(t, sdktrace.AlwaysSample())
		check(t, tel, tel.do(query, func(p *graphql.Params) { p.OperationName = secret }))
	})
	t.Run("no root type", func(t *testing.T) {
		// The operation is chosen, and cannot be planned.
		tel := newTelemetry(t, sdktrace.AlwaysSample())
		check(t, tel, tel.do("mutation { plain }"))
	})
	document, err := parser.Parse(parser.ParseParams{Source: query})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("Execute", func(t *testing.T) {
		tel := newTelemetry(t, sdktrace.AlwaysSample())
		check(t, tel, graphql.Execute(graphql.ExecuteParams{Schema: tel.schema, AST: document, OperationName: secret}))
	})
	t.Run("Execute in a resolver", func(t *testing.T) {
		tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocument(nil))
		outer := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
			"outer": {Type: graphql.String, Resolve: func(p graphql.ResolveParams) (interface{}, error) {
				graphql.Execute(graphql.ExecuteParams{Schema: p.Info.Schema, AST: document, Context: p.Context})
				return "done", nil
			}},
		}})
		schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: outer, Extensions: []graphql.Extension{
			otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithDocument(nil)),
		}})
		if err != nil {
			t.Fatal(err)
		}
		tel.do("{ outer }", func(p *graphql.Params) { p.Schema = schema })
		tel.expectNames("GraphQL Operation", "query")
		rejected := tel.span("GraphQL Operation")
		expectChild(t, rejected, tel.span("query"))
		// Not the document of the request around it.
		expectAttrs(t, rejected, "error.type=operation,graphql.error.count=1,graphql.processing.type=request")
	})
}

func TestValidationRule(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ missing }")
	want := "error.type=validation,graphql.error.rule=FieldsOnCorrectTypeRule"
	if got := encode(attribute.NewSet(tel.span("GraphQL Operation").Events()[0].Attributes...)); got != want {
		t.Errorf("event %q, want %q", got, want)
	}
}

// attr returns the value of an attribute of a span, and whether it has it.
func attr(span sdktrace.ReadOnlySpan, key string) (string, bool) {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.AsString(), true
		}
	}
	return "", false
}

// documentQuery has the secret in every kind of value that is replaced.
const documentQuery = `query Get($n: Int = 7) { a: hello(in: 12) b: hello(in: $n) users { team } c: fail @include(if: true) } # ` + secret

func TestDocument(t *testing.T) {
	// Without a function, the values of the client are replaced.
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocument(nil))
	tel.do(documentQuery)
	want := "query Get($n: Int = 0) {\n  a: hello(in: 0)\n  b: hello(in: $n)\n  users {\n    team\n  }\n  c: fail @include(if: true)\n}"
	if got, _ := attr(tel.span("query"), "graphql.document"); got != want {
		t.Errorf("document:\n%s\nwant:\n%s", got, want)
	}
	for _, key := range []string{"graphql.document.hash", "graphql.operation.signature"} {
		if got, ok := attr(tel.span("query"), key); ok {
			t.Errorf("%s = %q without its option", key, got)
		}
	}

	// A function gets the text as sent, and decides.
	sent := ""
	tel = newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocument(func(document string) string {
		sent = document
		return strings.ReplaceAll(document, secret, "?")
	}))
	tel.do(secret)
	if got, _ := attr(tel.span("GraphQL Operation"), "graphql.document"); got != "?" || sent != secret {
		t.Errorf("document %q, the function got %q", got, sent)
	}

	tel = newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocument(func(string) string { return "" }))
	tel.do(documentQuery)
	if got, ok := attr(tel.span("query"), "graphql.document"); ok {
		t.Errorf("document %q for an empty text", got)
	}
}

// deepDocument nests deeper than the default limit of the parser.
var deepDocument = strings.Repeat("{ a ", parser.DefaultMaxDepth+10) + strings.Repeat("}", parser.DefaultMaxDepth+10)

func mustParse(text string) *ast.Document {
	doc, err := parser.Parse(parser.ParseParams{Source: text, Options: parser.ParseOptions{MaxDepth: -1}})
	if err != nil {
		panic(err)
	}
	return doc
}

// What is recorded of a request that fails before its execution.
func TestDocumentOfFailures(t *testing.T) {
	all := []otelgql.Option{otelgql.WithDocument(nil), otelgql.WithDocumentHash(), otelgql.WithOperationSignature()}
	for name, test := range map[string]struct {
		query, operation    string
		maxDepth            int
		document, signature string
	}{
		// Refused by a limit of the server, which the default ones would accept.
		"limit": {query: `{ users { team } }`, maxDepth: 1},
		// It does not parse, so there is nothing to redact.
		"syntax": {query: `{ hello(in: "` + secret + `" }`},
		"validation": {query: `query Q { missing(x: "` + secret + `", y: ["` + secret + `"], z: {k: "` + secret + `"}) }`, operation: "Q",
			document: "query Q {\n  missing(x: \"\", y: [], z: {})\n}", signature: `query Q{missing(x:"",y:[],z:{})}`},
		// Accepted by a limit of the server above the default one.
		"deep": {query: deepDocument, maxDepth: -1, document: graphql.RedactLiterals(mustParse(deepDocument)), signature: "query" + strings.ReplaceAll(deepDocument, " ", "")},
		// The operation asked for is the one that is not there.
		"operation": {query: `query Q { hello(in: 3) }`, operation: secret, document: "query Q {\n  hello(in: 0)\n}"},
	} {
		tel := newTelemetry(t, sdktrace.AlwaysSample(), all...)
		tel.do(test.query, func(p *graphql.Params) {
			p.OperationName = test.operation
			p.ParseOptions.MaxDepth = test.maxDepth
		})
		span := tel.span("GraphQL Operation")
		if got, ok := attr(span, "graphql.document"); got != test.document || ok != (test.document != "") {
			t.Errorf("%s: document %q, present %v, want %q", name, got, ok, test.document)
		}
		if got, ok := attr(span, "graphql.operation.signature"); got != test.signature || ok != (test.signature != "") {
			t.Errorf("%s: signature %q, present %v, want %q", name, got, ok, test.signature)
		}
		sum := sha256.Sum256([]byte(test.query))
		if got, _ := attr(span, "graphql.document.hash"); got != "sha256:"+hex.EncodeToString(sum[:]) {
			t.Errorf("%s: hash %q", name, got)
		}
		if recorded := fmt.Sprint(span.Attributes(), span.Events()); strings.Contains(recorded, secret) {
			t.Errorf("%s: a value was recorded: %s", name, recorded)
		}
	}
}

func TestDocumentHashAndSignature(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocumentHash(), otelgql.WithOperationSignature())
	tel.do(documentQuery)
	span := tel.span("query")
	sum := sha256.Sum256([]byte(documentQuery))
	if got, _ := attr(span, "graphql.document.hash"); got != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Errorf("hash %q", got)
	}
	want := "query Get($n:Int=0){fail@include(if:true) hello(in:$n) hello(in:0) users{team}}"
	if got, _ := attr(span, "graphql.operation.signature"); got != want {
		t.Errorf("signature %q, want %q", got, want)
	}
	if got, ok := attr(span, "graphql.document"); ok {
		t.Errorf("document %q without its option", got)
	}

	// Another layout, other values and other aliases: the same signature, and
	// another hash.
	tel.spans.Reset()
	tel.do("query Get($n: Int = 1) {\n  users { team }\n  x: fail @include(if: true)\n  hello(in: 99)\n  y: hello(in: $n)\n}")
	again := tel.span("query")
	if got, _ := attr(again, "graphql.operation.signature"); got != want {
		t.Errorf("signature %q, want %q", got, want)
	}
	first, _ := attr(span, "graphql.document.hash")
	if second, _ := attr(again, "graphql.document.hash"); second == first || !strings.HasPrefix(second, "sha256:") {
		t.Errorf("hashes %q and %q", first, second)
	}
}

// A request that the server accepts with limits above the default ones is
// parsed with them again. Selection sets cannot nest deeper than the default
// and execute, but a value of a scalar of the application can.
func TestDocumentWithParseOptions(t *testing.T) {
	levels := parser.DefaultMaxDepth + 10
	query := "{ any(value: " + strings.Repeat("[", levels) + `"` + secret + `"` + strings.Repeat("]", levels) + ") }"
	anything := graphql.NewScalar(graphql.ScalarConfig{
		Name:         "Any",
		Serialize:    func(value interface{}) interface{} { return value },
		ParseValue:   func(value interface{}) interface{} { return value },
		ParseLiteral: func(ast.Value) interface{} { return "given" },
	})
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	schema, err := graphql.NewSchema(graphql.SchemaConfig{
		Query: graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
			"any": {Type: graphql.String, Args: graphql.FieldConfigArgument{"value": {Type: anything}},
				Resolve: func(graphql.ResolveParams) (interface{}, error) { return "ok", nil }},
		}}),
		Extensions: []graphql.Extension{otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithDocument(nil), otelgql.WithOperationSignature())},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result := tel.do(query, func(p *graphql.Params) { p.Schema = schema }); !result.HasErrors() {
		t.Fatal("the default limit accepts the document")
	}
	tel.spans.Reset()
	result := tel.do(query, func(p *graphql.Params) { p.Schema, p.ParseOptions.MaxDepth = schema, -1 })
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	span := tel.span("query")
	if got, _ := attr(span, "graphql.document"); got != "query {\n  any(value: [])\n}" {
		t.Errorf("document %.80q", got)
	}
	if got, _ := attr(span, "graphql.operation.signature"); got != "query{any(value:[])}" {
		t.Errorf("signature %.80q", got)
	}
}

// A request through Execute has the text of its document too.
func TestDocumentOfExecute(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithDocument(nil), otelgql.WithDocumentHash(), otelgql.WithOperationSignature())
	const query = `query A { hello(in: 5) } query B { plain }`
	document, err := parser.Parse(parser.ParseParams{Source: query})
	if err != nil {
		t.Fatal(err)
	}
	graphql.Execute(graphql.ExecuteParams{Schema: tel.schema, AST: document, OperationName: "B"})
	span := tel.span("query")
	if got, _ := attr(span, "graphql.document"); got != "query A {\n  hello(in: 0)\n}\n\nquery B {\n  plain\n}" {
		t.Errorf("document %q", got)
	}
	if got, _ := attr(span, "graphql.operation.signature"); got != "query B{plain}" {
		t.Errorf("signature %q", got)
	}
	sum := sha256.Sum256([]byte(query))
	if got, _ := attr(span, "graphql.document.hash"); got != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Errorf("hash %q", got)
	}
}

func TestBatches(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ users { posts team } }")
	tel.expectNames("GraphQL Batch User.posts", "GraphQL DataLoader Batch teams", "inner fetch", "inner posts", "query")
	posts, teams := tel.span("GraphQL Batch User.posts"), tel.span("GraphQL DataLoader Batch teams")
	expectChild(t, posts, tel.span("query"))
	expectChild(t, teams, tel.span("query"))
	expectChild(t, tel.span("inner posts"), posts)
	expectChild(t, tel.span("inner fetch"), teams)
	expectAttrs(t, posts, "graphql.batch.size=3,graphql.field.schema_coordinate=User.posts,graphql.processing.type=batch_resolve")
	expectAttrs(t, teams, "error.type=resolver,graphql.batch.failed_count=1,graphql.dataloader.batch.size=3,graphql.dataloader.name=teams,graphql.processing.type=dataloader_batch")
	if status := teams.Status(); status != (sdktrace.Status{Code: codes.Error}) {
		t.Errorf("status %v", status)
	}
	tel.expectPoints("graphql.batch.duration",
		"1 error.type=resolver,graphql.batch.kind=loader,graphql.batch.name=teams",
		"1 graphql.batch.kind=field,graphql.batch.name=User.posts")
	tel.expectPoints("graphql.batch.size",
		"1 sum=3 graphql.batch.kind=field,graphql.batch.name=User.posts",
		"1 sum=3 graphql.batch.kind=loader,graphql.batch.name=teams")
}

// What is recorded for a batch is kept by its name. Names beyond those that an
// application has, such as one made for each request, are recorded all the same.
func TestBatchNames(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	ext := otelgql.New(otelgql.WithTracerProvider(tel.tracer),
		otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader), sdkmetric.WithCardinalityLimit(10000))))
	const names = 1200
	var wg sync.WaitGroup
	for i := range names {
		wg.Go(func() {
			for _, kind := range []graphql.BatchKind{graphql.BatchField, graphql.BatchLoader} {
				for range 2 {
					_, finish := ext.BatchDidStart(context.Background(), graphql.BatchInfo{Kind: kind, Name: fmt.Sprint("n", i), Size: 3})
					finish(0, nil)
				}
				_, finish := ext.BatchDidStart(context.Background(), graphql.BatchInfo{Kind: kind, Name: fmt.Sprint("n", i), Size: 3})
				finish(3, errors.New("failed"))
			}
		})
	}
	wg.Wait()
	points := tel.points("graphql.batch.size")
	if len(points) != 2*names {
		t.Fatalf("%d series, want %d", len(points), 2*names)
	}
	// Each name has its calls and its failure, kept or not.
	durations := tel.points("graphql.batch.duration")
	recorded := map[string]bool{}
	for _, point := range slices.Concat(points, durations) {
		recorded[point] = true
	}
	for _, kind := range []string{"field", "loader"} {
		for i := range names {
			attrs := fmt.Sprint("graphql.batch.kind=", kind, ",graphql.batch.name=n", i)
			for _, want := range []string{"3 sum=9 " + attrs, "2 " + attrs, "1 error.type=resolver," + attrs} {
				if !recorded[want] {
					t.Fatalf("no point %q", want)
				}
			}
		}
	}
	if len(durations) != 4*names {
		t.Errorf("%d series of durations, want %d", len(durations), 4*names)
	}
	if spans := len(tel.spans.Ended()); spans != 6*names {
		t.Errorf("%d spans, want %d", spans, 6*names)
	}
}

// seenBySampler is a sampler that samples everything and keeps the attributes
// each span starts with.
type seenBySampler struct {
	mu    sync.Mutex
	attrs map[string]string
}

func (s *seenBySampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attrs[p.Name] = encode(attribute.NewSet(p.Attributes...))
	return sdktrace.AlwaysSample().ShouldSample(p)
}

func (*seenBySampler) Description() string { return "seenBySampler" }

// A sampler sees the attributes of the span of an operation, and only the name
// of that of a batch, whose attributes are set once it is recorded.
func TestSamplerAttributes(t *testing.T) {
	sampler := &seenBySampler{attrs: map[string]string{}}
	tel := newTelemetry(t, sampler)
	tel.do("query Get { users { posts team } }")
	want := map[string]string{
		"query":                          "graphql.operation.name=Get,graphql.operation.type=query,graphql.processing.type=request",
		"GraphQL Batch User.posts":       "",
		"GraphQL DataLoader Batch teams": "",
		"inner posts":                    "",
		"inner fetch":                    "",
	}
	if !maps.Equal(sampler.attrs, want) {
		t.Errorf("the sampler saw %q, want %q", sampler.attrs, want)
	}
	expectAttrs(t, tel.span("GraphQL Batch User.posts"), "graphql.batch.size=3,graphql.field.schema_coordinate=User.posts,graphql.processing.type=batch_resolve")
}

func TestBatchPanic(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.do("{ users { broken } }")
	expectAttrs(t, tel.span("GraphQL Batch User.broken"),
		"error.type=panic,graphql.batch.failed_count=3,graphql.batch.size=3,graphql.field.schema_coordinate=User.broken,graphql.processing.type=batch_resolve")
}

func TestFieldSpans(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil), otelgql.WithErrorMessages())
	tel.do("{ plain hello fail users { id posts } }")
	tel.expectNames("GraphQL Batch User.posts", "Query.fail", "Query.hello", "Query.users", "inner hello", "inner posts", "query")
	expectChild(t, tel.span("Query.hello"), tel.span("query"))
	expectChild(t, tel.span("inner hello"), tel.span("Query.hello"))
	expectChild(t, tel.span("GraphQL Batch User.posts"), tel.span("Query.users"))
	fail := tel.span("Query.fail")
	expectAttrs(t, fail, "error.type=resolver,graphql.field.name=fail,graphql.field.parent_type=Query,graphql.field.schema_coordinate=Query.fail,graphql.processing.type=resolve")
	if want := (sdktrace.Status{Code: codes.Error, Description: "failed with s3cret"}); fail.Status() != want {
		t.Errorf("status %v, want %v", fail.Status(), want)
	}
}

func TestFieldSpansOfDerivedTypes(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	derived := graphql.ObjectOf[user](graphql.NewTypeRegistry(), graphql.ObjectOfConfig{Name: "Derived"})
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"user": {Type: derived, Resolve: func(graphql.ResolveParams) (interface{}, error) { return user{1}, nil }},
	}})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: []graphql.Extension{
		otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithFieldSpans(nil)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	result := tel.do("{ user { id } __schema { queryType { name } } }", func(p *graphql.Params) { p.Schema = schema })
	if result.HasErrors() {
		t.Fatal(result.Errors)
	}
	tel.expectNames("Query.user", "query")
}

func TestFieldPaths(t *testing.T) {
	query := "{ " + secret + ": fail }"
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil))
	tel.do(query)
	event := encode(attribute.NewSet(tel.span("query").Events()[0].Attributes...))
	if event != "error.type=resolver,graphql.field.name=fail" {
		t.Errorf("event %s", event)
	}
	for _, span := range tel.spans.Ended() {
		if recorded := fmt.Sprint(span.Name(), span.Attributes(), span.Events(), span.Status()); strings.Contains(recorded, secret) {
			t.Errorf("an alias was recorded: %s", recorded)
		}
	}

	tel = newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil), otelgql.WithFieldPaths())
	tel.do(query)
	event = encode(attribute.NewSet(tel.span("query").Events()[0].Attributes...))
	want := "graphql.field.path=" + secret
	if field := attrs(tel.span("Query.fail")); !strings.Contains(field, want) || !strings.Contains(event, want) {
		t.Errorf("span %s, event %s", field, event)
	}
}

func TestPanicInOptions(t *testing.T) {
	var reported []string
	previous := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { reported = append(reported, err.Error()) }))
	defer otel.SetErrorHandler(previous)
	tel := newTelemetry(t, sdktrace.AlwaysSample(),
		otelgql.WithDocument(func(document string) string { panic(document) }),
		otelgql.WithFieldSpans(func(*graphql.ResolveInfo) bool { panic("filter") }))
	if result := tel.do("{ plain }"); result.HasErrors() {
		t.Error(result.Errors)
	}
	tel.do("{ missing }")
	tel.expectNames("GraphQL Operation", "query")
	expectAttrs(t, tel.span("query"), "graphql.operation.type=query,graphql.processing.type=request")
	document := "otelgql: the function of WithDocument panicked with a string"
	if want := []string{document, "otelgql: the function of WithFieldSpans panicked with a string", document}; !slices.Equal(reported, want) {
		t.Errorf("reported %q, want %q", reported, want)
	}
}

// nilError is an error whose methods panic for a nil pointer.
type nilError struct{ err error }

func (e *nilError) Error() string { return e.err.Error() }

func (e *nilError) Unwrap() error { return e.err }

func TestPanicInError(t *testing.T) {
	previous := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	defer otel.SetErrorHandler(previous)
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil), otelgql.WithErrorMessages())
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"field": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return nil, (*nilError)(nil)
		}},
		"batch": {Type: graphql.String, BatchResolve: func([]graphql.ResolveParams) []graphql.BatchResult {
			return []graphql.BatchResult{{Err: (*nilError)(nil)}}
		}},
	}})
	plain, err := graphql.NewSchema(graphql.SchemaConfig{Query: query})
	if err != nil {
		t.Fatal(err)
	}
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: []graphql.Extension{
		otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithFieldSpans(nil), otelgql.WithErrorMessages()),
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"{ field }", "{ batch }"} {
		result := tel.do(query, func(p *graphql.Params) { p.Schema = schema })
		want := tel.do(query, func(p *graphql.Params) { p.Schema = plain })
		if got, want := fmt.Sprint(result.Data, result.Errors), fmt.Sprint(want.Data, want.Errors); got != want {
			t.Errorf("%s: %s with the extension, %s without", query, got, want)
		}
	}
	tel.expectNames("GraphQL Batch Query.batch", "Query.field", "query", "query")
	for _, name := range []string{"GraphQL Batch Query.batch", "Query.field"} {
		if got := attrs(tel.span(name)); !strings.HasPrefix(got, "error.type=resolver,") {
			t.Errorf("attributes of %q: %s", name, got)
		}
	}
}

// startedSpans is a sampler that samples nothing and keeps the names of the
// spans it is asked about, which are those that are started.
type startedSpans struct{ names []string }

func (s *startedSpans) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	s.names = append(s.names, p.Name)
	return sdktrace.NeverSample().ShouldSample(p)
}

func (*startedSpans) Description() string { return "startedSpans" }

// dropFields is a sampler that drops the spans of fields.
type dropFields struct{ sdktrace.Sampler }

func (s dropFields) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if strings.Contains(p.Name, ".") {
		return sdktrace.NeverSample().ShouldSample(p)
	}
	return s.Sampler.ShouldSample(p)
}

// countedError counts the calls of its Error method.
type countedError struct{ calls *int }

func (e countedError) Error() string { *e.calls++; return "counted" }

func TestDroppedFieldSpan(t *testing.T) {
	calls := 0
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"field": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return nil, countedError{&calls}
		}},
	}})
	count := func(ext ...graphql.Extension) int {
		schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: ext})
		if err != nil {
			t.Fatal(err)
		}
		calls = 0
		graphql.Do(graphql.Params{Schema: schema, RequestString: "{ field }"})
		return calls
	}
	tel := newTelemetry(t, dropFields{sdktrace.AlwaysSample()})
	got := count(otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithFieldSpans(nil), otelgql.WithErrorMessages()))
	if want := count(); got != want {
		t.Errorf("Error called %d times, want %d as without the extension", got, want)
	}
	tel.expectNames("query")
}

// slowEnd is a span processor that takes long to export a span.
type slowEnd struct {
	sdktrace.SpanProcessor
	delay time.Duration
}

func (p slowEnd) OnEnd(sdktrace.ReadOnlySpan) { time.Sleep(p.delay) }

func TestDurationWithoutExport(t *testing.T) {
	const delay = 200 * time.Millisecond
	for query, name := range map[string]string{
		"{ plain }":            "graphql.server.request.duration",
		"{ missing }":          "graphql.server.request.duration",
		"{ users { broken } }": "graphql.batch.duration",
	} {
		tel := newTelemetry(t, sdktrace.AlwaysSample())
		tel.tracer.RegisterSpanProcessor(slowEnd{tracetest.NewSpanRecorder(), delay})
		tel.do(query)
		if seconds := tel.seconds(name); len(tel.points(name)) != 1 || seconds >= delay.Seconds() {
			t.Errorf("%s: %s is %vs, want less than the %v of the export", query, name, seconds, delay)
		}
	}
}

// second is an extension with a name of its own.
type second struct{ *otelgql.Extension }

func (second) Name() string { return "second" }

func TestTwoExtensions(t *testing.T) {
	tel, other := newTelemetry(t, sdktrace.AlwaysSample()), newTelemetry(t, sdktrace.AlwaysSample())
	tel.schema.AddExtensions(second{otelgql.New(otelgql.WithTracerProvider(other.tracer))})
	tel.do("subscription { tick }")
	tel.expectNames("subscription")
	other.expectNames("subscription")
}

func TestSharedOptions(t *testing.T) {
	opts := []otelgql.Option{otelgql.WithDocument(nil), otelgql.WithFieldSpans(nil)}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { otelgql.New(opts...) })
	}
	wg.Wait()
}

func TestFieldDepth(t *testing.T) {
	const query = "{ hello users { id team } }"
	for depth, want := range map[int][]string{
		-1: {"GraphQL DataLoader Batch teams", "Query.hello", "Query.users", "User.id", "User.id", "User.id", "User.team", "User.team", "User.team", "inner fetch", "inner hello", "query"},
		0:  {"GraphQL DataLoader Batch teams", "Query.hello", "Query.users", "User.id", "User.id", "User.id", "User.team", "User.team", "User.team", "inner fetch", "inner hello", "query"},
		1:  {"GraphQL DataLoader Batch teams", "Query.hello", "Query.users", "inner fetch", "inner hello", "query"},
		// The items of the list are at its level.
		2: {"GraphQL DataLoader Batch teams", "Query.hello", "Query.users", "User.id", "User.id", "User.id", "User.team", "User.team", "User.team", "inner fetch", "inner hello", "query"},
	} {
		var calls atomic.Int32
		tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldDepth(depth),
			otelgql.WithFieldSpans(func(*graphql.ResolveInfo) bool { calls.Add(1); return true }))
		tel.do(query)
		called := int(calls.Load())
		if got := tel.names(); !slices.Equal(got, want) {
			t.Errorf("depth %d: spans %q, want %q", depth, got, want)
		}
		// The filter is not asked about the fields left out.
		if fields := len(want) - 4; called != fields {
			t.Errorf("depth %d: the filter was called %d times, want %d", depth, called, fields)
		}
	}
}

// A limit above one leaves out the levels below it.
func TestFieldDepth_Levels(t *testing.T) {
	leaf := func(graphql.ResolveParams) (interface{}, error) { return "leaf", nil }
	node := func(graphql.ResolveParams) (interface{}, error) { return []struct{}{{}, {}}, nil }
	third := graphql.NewObject(graphql.ObjectConfig{Name: "Third", Fields: graphql.Fields{"c": {Type: graphql.String, Resolve: leaf}}})
	second := graphql.NewObject(graphql.ObjectConfig{Name: "Second", Fields: graphql.Fields{"b": {Type: graphql.NewList(third), Resolve: node}}})
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{"a": {Type: graphql.NewList(second), Resolve: node}}})
	for depth, want := range map[int][]string{
		1: {"Query.a", "query"},
		2: {"Query.a", "Second.b", "Second.b", "query"},
		3: {"Query.a", "Second.b", "Second.b", "Third.c", "Third.c", "Third.c", "Third.c", "query"},
	} {
		var calls atomic.Int32
		tel := newTelemetry(t, sdktrace.AlwaysSample())
		schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: []graphql.Extension{
			otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithFieldDepth(depth),
				otelgql.WithFieldSpans(func(*graphql.ResolveInfo) bool { calls.Add(1); return true })),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if result := tel.do("{ a { b { c } } }", func(p *graphql.Params) { p.Schema = schema }); result.HasErrors() {
			t.Fatal(result.Errors)
		}
		if got := tel.names(); !slices.Equal(got, want) {
			t.Errorf("depth %d: spans %q, want %q", depth, got, want)
		}
		if got := int(calls.Load()); got != len(want)-1 {
			t.Errorf("depth %d: the filter was called %d times, want %d", depth, got, len(want)-1)
		}
	}
}

type tenantKey struct{}

func TestOperationAttributes(t *testing.T) {
	calls := 0
	attributes := otelgql.WithOperationAttributes(func(ctx context.Context, operation graphql.OperationInfo) []attribute.KeyValue {
		calls++
		tenant, _ := ctx.Value(tenantKey{}).(string)
		return []attribute.KeyValue{
			attribute.String("app.tenant", tenant), attribute.String("app.operation", operation.Name),
			// Keys of the package keep the values it gives them.
			attribute.String("graphql.operation.type", "mutation"), attribute.String("graphql.processing.type", "other"),
		}
	})
	ctx := context.WithValue(context.Background(), tenantKey{}, "acme")
	tel := newTelemetry(t, sdktrace.AlwaysSample(), attributes)
	tel.do("query Get { plain users { posts } }", func(p *graphql.Params) { p.Context = ctx })
	expectAttrs(t, tel.span("query"), "app.operation=Get,app.tenant=acme,graphql.operation.name=Get,graphql.operation.type=query,graphql.processing.type=request")
	// Only the span of the operation has them, and no metric.
	if got := attrs(tel.span("GraphQL Batch User.posts")); strings.Contains(got, "app.") {
		t.Errorf("attributes of the batch: %s", got)
	}
	tel.expectPoints("graphql.server.request.duration", "1 graphql.operation.type=query")

	tel = newTelemetry(t, sdktrace.NeverSample(), attributes)
	calls = 0
	tel.do("{ plain }")
	if calls != 0 {
		t.Error("called for a request that is not sampled")
	}

	var reported []string
	previous := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { reported = append(reported, err.Error()) }))
	defer otel.SetErrorHandler(previous)
	tel = newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithOperationAttributes(
		func(context.Context, graphql.OperationInfo) []attribute.KeyValue { panic(secret) }))
	if result := tel.do("{ plain }"); result.HasErrors() {
		t.Error(result.Errors)
	}
	expectAttrs(t, tel.span("query"), "graphql.operation.type=query,graphql.processing.type=request")
	if want := []string{"otelgql: the function of WithOperationAttributes panicked with a string"}; !slices.Equal(reported, want) {
		t.Errorf("reported %q, want %q", reported, want)
	}
}

func TestFieldSpanFilter(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(func(info *graphql.ResolveInfo) bool {
		return info.FieldName == "id"
	}))
	tel.do("{ users { id } }")
	tel.expectNames("User.id", "User.id", "User.id", "query")
}

func TestDiscardedField(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil))
	release := make(chan struct{})
	query := graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
		"slow": {Type: graphql.String, Concurrency: graphql.FieldConcurrencyOn, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			<-release
			return nil, nil
		}},
		"required": {Type: graphql.NewNonNull(graphql.String), Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return nil, errors.New("failed")
		}},
	}})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: query, Extensions: []graphql.Extension{
		otelgql.New(otelgql.WithTracerProvider(tel.tracer), otelgql.WithFieldSpans(nil)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	tel.do("{ slow required }", func(p *graphql.Params) { p.Schema = schema })
	close(release)
	tel.expectNames("Query.required", "Query.slow", "query")
	slow := tel.span("Query.slow")
	if got := attrs(slow); !strings.HasPrefix(got, "graphql.field.discarded=true,") || slow.Status().Code != codes.Unset {
		t.Errorf("attributes %s, status %v", got, slow.Status())
	}
}

// broken is an extension that fails after the one under test started.
type broken struct{ *otelgql.Extension }

func (broken) Name() string { return "broken" }

func (broken) ResolveFieldDidStart(context.Context, *graphql.ResolveInfo) (context.Context, graphql.ResolveFieldFinishFunc) {
	panic("broken")
}

func (broken) OperationDidStart(ctx context.Context, _ graphql.OperationInfo) (context.Context, graphql.OperationHooks) {
	return ctx, graphql.OperationHooks{}
}

func (broken) ExecutionDidStart(ctx context.Context) (context.Context, graphql.ExecutionFinishFunc) {
	return ctx, func(*graphql.Result) {}
}

func TestErrorOfUnknownKind(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.schema.AddExtensions(broken{otelgql.New()})
	tel.do("{ plain }")
	tel.expectPoints("graphql.server.request.duration", "1 error.type=_OTHER,graphql.operation.type=query")
}

func TestUnsampled(t *testing.T) {
	called := false
	tel := newTelemetry(t, sdktrace.NeverSample(),
		otelgql.WithFieldSpans(func(*graphql.ResolveInfo) bool { called = true; return true }),
		otelgql.WithDocument(func(string) string { called = true; return "" }))
	tel.do("{ hello users { posts } }")
	tel.do("{ missing }")
	tel.do("{ users { team } }")
	tel.expectNames()
	if called {
		t.Error("work done for a request that is not sampled")
	}
	tel.expectPoints("graphql.server.request.duration",
		"1 error.type=resolver,graphql.operation.type=query", "1 error.type=validation", "1 graphql.operation.type=query")
	tel.expectPoints("graphql.batch.duration",
		"1 error.type=resolver,graphql.batch.kind=loader,graphql.batch.name=teams",
		"1 graphql.batch.kind=field,graphql.batch.name=User.posts")
}

func TestNestedExecution(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithOperationNameInSpanName(), otelgql.WithDocument(nil))
	if result := tel.do("query Outer { nested }"); result.HasErrors() {
		t.Fatal(result.Errors)
	}
	outer, nested := tel.span("query Outer"), tel.span("query Inner")
	expectChild(t, nested, outer)
	expectChild(t, tel.span("inner hello"), nested)
	if got := attrs(nested); !strings.Contains(got, "graphql.document=query Inner {\n  hello\n}") {
		t.Errorf("attributes %s", got)
	}
}

func TestSubscriptionEvents(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	ctx, socket := tel.tracer.Tracer("http").Start(context.Background(), "socket")
	for result := range graphql.Subscribe(graphql.Params{Schema: tel.schema, RequestString: "subscription Ticks { tick }", Context: ctx}) {
		if result.HasErrors() {
			t.Fatal(result.Errors)
		}
	}
	socket.End()
	tel.expectNames("GraphQL Subscription Event", "GraphQL Subscription Event", "socket")
	for _, span := range tel.spans.Ended() {
		if span.Name() == "socket" {
			continue
		}
		if span.Parent().IsValid() || len(span.Links()) != 1 || span.Links()[0].SpanContext.SpanID() != socket.SpanContext().SpanID() {
			t.Errorf("parent %v, links %v", span.Parent(), span.Links())
		}
		expectAttrs(t, span, "graphql.operation.name=Ticks,graphql.operation.type=subscription,graphql.processing.type=subscription_event")
	}
	tel.expectPoints("graphql.server.request.duration")
	tel.expectPoints("graphql.server.subscription.event.duration", "2 graphql.operation.type=subscription")
}

func TestConcurrentRequests(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil))
	cache := graphql.NewPlanCache(graphql.PlanCacheOptions{})
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			tel.do("{ hello users { posts team } }", func(p *graphql.Params) { p.PlanCache = cache })
		})
	}
	wg.Wait()
	tel.expectPoints("graphql.server.request.duration", "50 error.type=resolver,graphql.operation.type=query")
	if started, ended := len(tel.spans.Started()), len(tel.spans.Ended()); started != ended {
		t.Errorf("%d spans started and %d ended", started, ended)
	}
}

func TestGlobalProviders(t *testing.T) {
	tel := newTelemetry(t, sdktrace.AlwaysSample())
	tel.reader = sdkmetric.NewManualReader()
	// Not the previous ones: the defaults delegate to those set below for good.
	defer func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	}()
	otel.SetTracerProvider(tel.tracer)
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(tel.reader)))
	schema := newSchema(t, otelgql.New())
	result := tel.do("{ plain }", func(p *graphql.Params) { p.Schema = schema })
	if result.HasErrors() || result.Extensions != nil {
		t.Errorf("errors %v, extensions %v", result.Errors, result.Extensions)
	}
	tel.expectNames("query")
	tel.expectPoints("graphql.server.request.duration", "1 graphql.operation.type=query")
}

func BenchmarkDo(b *testing.B) {
	run := func(b *testing.B, schema graphql.Schema) {
		b.ReportAllocs()
		cache := graphql.NewPlanCache(graphql.PlanCacheOptions{})
		for b.Loop() {
			result := graphql.Do(graphql.Params{Schema: schema, RequestString: "query Get { plain users { id posts } }", PlanCache: cache})
			if result.HasErrors() {
				b.Fatal(result.Errors)
			}
		}
	}
	sampled := func(sampler sdktrace.Sampler, opts ...otelgql.Option) graphql.Schema {
		return newSchema(b, otelgql.New(append(opts,
			otelgql.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler))),
			otelgql.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))))...))
	}
	b.Run("none", func(b *testing.B) { run(b, newSchema(b)) })
	b.Run("noProvider", func(b *testing.B) { run(b, newSchema(b, otelgql.New())) })
	b.Run("unsampled", func(b *testing.B) { run(b, sampled(sdktrace.NeverSample())) })
	b.Run("sampled", func(b *testing.B) { run(b, sampled(sdktrace.AlwaysSample())) })
	b.Run("fields", func(b *testing.B) { run(b, sampled(sdktrace.AlwaysSample(), otelgql.WithFieldSpans(nil))) })
	b.Run("document", func(b *testing.B) {
		run(b, sampled(sdktrace.AlwaysSample(), otelgql.WithDocument(nil), otelgql.WithDocumentHash(), otelgql.WithOperationSignature()))
	})
}
