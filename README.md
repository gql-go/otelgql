# otelgql

OpenTelemetry traces and metrics for
[`github.com/gql-go/graphql`](https://github.com/gql-go/graphql).

> Not released yet. It needs the extension hooks of `graphql` v0.21.0, which is
> not released either: `go.mod` points to a commit of its `master` branch.

## Use

Add the extension to the schema:

```go
schema, err := graphql.NewSchema(graphql.SchemaConfig{
	Query:      query,
	Extensions: []graphql.Extension{otelgql.New()},
})
```

It uses the global tracer and meter providers, or those of
`WithTracerProvider` and `WithMeterProvider`. Pass the context of the HTTP
request in `graphql.Params.Context`, so that the spans join its trace.

## Spans

| Span | Name | When |
| --- | --- | --- |
| Operation | `query`, `mutation` or `subscription`; `GraphQL Operation` when the document is not valid | Each request |
| Subscription event | `GraphQL Subscription Event` | Each event; a trace of its own, linked to the span of the subscription's context |
| Batch | `GraphQL Batch User.posts`, or the name of the loader | Each call of a `BatchResolve` and each fetch of a `Loader` |
| Field | `User.name` | Only with `WithFieldSpans` |

Without a filter, `WithFieldSpans` selects the fields with a `Resolve`
function. Those of a type that `ObjectOf` derives from a struct all have one,
so pass a filter for such a schema until
[they can be told apart](https://github.com/gql-go/graphql/issues/653).

Resolvers and fetch functions receive a context with the span, so that the
spans of a database or HTTP client are its children.

A span with errors has the status `Error`, the `error.type` attribute, and an
event for each of the first 10 errors with its type, and the name of its field
or its validation rule.
`error.type` is one of `syntax`, `validation`, `operation`, `variables`,
`resolver`, `panic`, `execution`, `context` and `_OTHER`.

Not recorded yet: a request whose operation cannot be chosen, such as one with
an unknown `operationName`, which needs
[a hook in `graphql`](https://github.com/gql-go/graphql/issues/652), and the
start of a subscription, only its events.

## Metrics

| Metric | Unit | Attributes |
| --- | --- | --- |
| `graphql.server.request.duration` | `s` | `graphql.operation.type`, `error.type` |
| `graphql.server.subscription.event.duration` | `s` | `graphql.operation.type`, `error.type` |
| `graphql.batch.duration` | `s` | `graphql.batch.kind`, `graphql.batch.name`, `error.type` |
| `graphql.batch.size` | `{item}` | `graphql.batch.kind`, `graphql.batch.name` |

All are histograms, whose count is the number of operations or batches. They
include the requests that are not sampled. The name of a batch is the field or
the `LoaderConfig.Name`: give each loader a fixed one, since each name makes a
new series.

## Options

| Option | Effect |
| --- | --- |
| `WithOperationNameInSpanName` | Names spans as `query GetUser` |
| `WithOperationNameInMetrics` | Adds `graphql.operation.name` to the metrics of operations |
| `WithFieldSpans` | Adds a span for each field that a filter selects |
| `WithDocument` | Records the text of the request, after a function redacts it |
| `WithErrorMessages` | Records the messages of errors |
| `WithFieldPaths` | Records the path of a field in the result, such as `users[0].name`, in its span and in the events of its errors |

Clients choose operation names, so the first two are for applications that
know their operations, such as those with persisted queries. Documents, error
messages and paths, whose aliases the client chooses, may hold what a client
sent, so they are recorded only when asked for. No attribute has the values of
variables, but the message of an error may quote one: that of an invalid
variable does.

## Names

The attributes of operations follow the
[semantic conventions for GraphQL](https://opentelemetry.io/docs/specs/semconv/graphql/graphql-spans/),
which are in development. The conventions do not cover the other names yet, so
they may change in a minor release.
