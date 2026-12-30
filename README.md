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
| Operation | `query`, `mutation` or `subscription`; `GraphQL Operation` when the document is not valid or has no operation to run | Each request |
| Subscription event | `GraphQL Subscription Event` | Each event; a trace of its own, linked to the span of the subscription's context |
| Batch | `GraphQL Batch User.posts` | Each call of a `BatchResolve` |
| Loader | `GraphQL DataLoader Batch`, followed by the name of the loader | Each fetch of a `Loader` |
| Field | `User.name` | Only with `WithFieldSpans` |
| Parsing, validation | `GraphQL Document Parsing`, `GraphQL Document Validation` | Only with `WithPhases`, below the span of the operation |

The span of a batch resolver has `graphql.field.schema_coordinate` and
`graphql.batch.size`, and that of a loader `graphql.dataloader.name` and
`graphql.dataloader.batch.size`. When some of its calls or keys fail, either has
their number in `graphql.batch.failed_count`. These attributes are set once the
span is known to be recorded: a sampler, and a span processor in `OnStart`, see
the name of such a span and not its attributes, which `OnEnd` has.

Without a filter, `WithFieldSpans` selects the fields to which the application
gave a `Resolve` function, so those that `ObjectOf` derives from a struct have no
span.

The span of an operation has the kind `INTERNAL`, so that the span of the HTTP
server around it stays the only `SERVER` one of the request. Pass
`WithSpanKind(trace.SpanKindServer)` when nothing else records the request. Each
span tells what it is in `graphql.processing.type`: `request`,
`subscription_event`, `resolve`, `batch_resolve`, `dataloader_batch`, `parse` or
`validate`. The last two also have `graphql.plan.cached` when the plan came from
a `PlanCache`.

Resolvers and fetch functions receive a context with the span, so that the
spans of a database or HTTP client are its children.

A span with errors has the status `Error` and the `error.type` attribute. That
of an operation or of a subscription event also has the
number of errors in `graphql.error.count`, and an
event for each of the first 10 errors with its type, and the name of its field
or its validation rule.
`error.type` is one of `syntax`, `validation`, `operation`, `variables`,
`resolver`, `panic`, `execution`, `context` and `_OTHER`.

The start of a subscription is not recorded, only its events. A call of
`graphql.Execute` whose operation cannot be chosen or planned is recorded with a
duration near zero, since the first hook that it calls is the one that reports
the failure.

## Metrics

| Metric | Unit | Attributes |
| --- | --- | --- |
| `graphql.server.request.duration` | `s` | `graphql.operation.type`, `error.type` |
| `graphql.server.subscription.event.duration` | `s` | `graphql.operation.type`, `error.type` |
| `graphql.batch.duration` | `s` | `graphql.batch.kind`, `graphql.batch.name`, `error.type` |
| `graphql.batch.size` | `{item}` | `graphql.batch.kind`, `graphql.batch.name` |
| `graphql.server.request.active` | `{request}` | `graphql.operation.type` |
| `graphql.server.response.error_count` | `{error}` | `graphql.operation.type` |
| `graphql.server.processing.duration` | `s` | `graphql.processing.type`, `graphql.plan.cached`, `error.type` |

All are histograms, whose count is the number of operations or batches, but
`graphql.server.request.active`, an up-down counter of the operations in
execution. They include the requests that are not sampled.
`graphql.server.response.error_count` has only the responses with errors, so
its count is how many there were. `graphql.server.processing.duration` is
recorded only with `WithPhases`, for the stages `parse`, `validate` and
`execute`. The execution is timed between the hooks of this extension, so it
includes the start hooks of the extensions registered after it and the finish
functions of those registered before it. With a plan from a `PlanCache`, the
first two stages take almost no time and have `graphql.plan.cached`. The name of a batch is the field or
the `LoaderConfig.Name`: give each loader a fixed one, since each name makes a
new series.

## Options

| Option | Effect |
| --- | --- |
| `WithSpanKind` | Sets the kind of the span of an operation |
| `WithOperationNameInSpanName` | Names spans as `query GetUser` |
| `WithOperationNameInMetrics` | Adds `graphql.operation.name` to the durations of requests and of subscription events and to the error count; the active requests and the stages never have it |
| `WithPhases` | Records the parsing and the validation as spans, and the duration of each stage |
| `WithFieldSpans` | Adds a span for each field that a filter selects |
| `WithFieldDepth` | Limits those spans to the first levels of the result |
| `WithOperationAttributes` | Adds attributes of the application, such as the client or the tenant, to the span of each operation |
| `WithDocument` | Records the text of the request without its values, or as a function of the application returns it |
| `WithDocumentHash` | Records the SHA-256 of the text of the request as sent |
| `WithOperationSignature` | Records a text that is the same for every request of one operation |
| `WithErrorMessages` | Records the messages of errors |
| `WithFieldPaths` | Records the path of a field in the result, such as `users[0].name`, in its span and in the events of its errors |

A field below a list has a span for each item, so a list of a thousand items
makes a thousand spans for each field selected below it: `WithFieldDepth` and
the filter of `WithFieldSpans` keep that in hand.

The function of `WithOperationAttributes` receives the context of the request,
where the application keeps what identifies it, and the operation. Its
attributes go to the span only: in a metric, each value would be a new series.

Clients choose operation names, so the two options about them are for
applications that know their operations, such as those with persisted queries.

### The document

Three options record something of the text of a request, each in an attribute
of the span of its operation:

- `WithDocument(nil)` records the text in `graphql.document` without the values
  that a client wrote in it: each number is `0`, each string `""`, each list
  `[]` and each input object `{}`, as `graphql.RedactLiterals` prints it. Enum
  values, booleans, names and aliases stay. A request that does not parse has
  no text. With a function, the function receives the text as sent and returns
  what to record.
- `WithDocumentHash` records `graphql.document.hash`, the SHA-256 of the text
  as sent, such as `sha256:4004...`. It is the hash that persisted queries use.
- `WithOperationSignature` records `graphql.operation.signature`, which is
  the same for the requests of one operation whatever their numbers, strings,
  lists and input objects, their aliases, order and layout, as
  `graphql.OperationSignature` makes it: group by it. Enum values and booleans
  stay, so `@include(if: true)` and `@include(if: false)` are two signatures.

The redacted text and the signature come from parsing the text again, for
recorded spans only, with the `ParseOptions` of the request. A request that the
parser refused has neither; a function given to `WithDocument` still receives
its text. For `graphql.Execute`, the text is the source of the document, parsed
with the default limits: a document that the application changed after parsing
it is recorded as it was parsed.

None of them is safe whatever the client is: the names of an operation, of its
variables and of its fragments are the client's, and so are the aliases. Error
messages and paths may also hold what a client sent, so they are recorded only
when asked for. No attribute has the values of variables, but the message of
an error may quote one: that of an invalid variable does.

## Names

The attributes of operations follow the
[semantic conventions for GraphQL](https://opentelemetry.io/docs/specs/semconv/graphql/graphql-spans/),
which are in development. The conventions do not cover the other names yet, so
they may change in a minor release.
