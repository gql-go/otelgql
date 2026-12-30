package otelgql

import "go.opentelemetry.io/otel/attribute"

// The names that the released semantic conventions do not have. Those that
// the draft of the GraphQL conventions names are as it has them.
const (
	spanUnknownOperation  = "GraphQL Operation"
	spanSubscriptionEvent = "GraphQL Subscription Event"
	spanBatch             = "GraphQL Batch"
	spanLoaderBatch       = "GraphQL DataLoader Batch"
	spanParsing           = "GraphQL Document Parsing"
	spanValidation        = "GraphQL Document Validation"

	eventError = "graphql.error"

	metricRequestDuration = "graphql.server.request.duration"
	metricEventDuration   = "graphql.server.subscription.event.duration"
	metricBatchDuration   = "graphql.batch.duration"
	metricBatchSize       = "graphql.batch.size"

	metricRequestActive      = "graphql.server.request.active"
	metricErrorCount         = "graphql.server.response.error_count"
	metricProcessingDuration = "graphql.server.processing.duration"

	keyProcessingType = attribute.Key("graphql.processing.type")
	keyPlanCached     = attribute.Key("graphql.plan.cached")

	keyDocumentHash       = attribute.Key("graphql.document.hash")
	keyOperationSignature = attribute.Key("graphql.operation.signature")

	keyErrorCount   = attribute.Key("graphql.error.count")
	keyErrorMessage = attribute.Key("graphql.error.message")
	keyErrorRule    = attribute.Key("graphql.error.rule")

	keyFieldName       = attribute.Key("graphql.field.name")
	keyFieldParentType = attribute.Key("graphql.field.parent_type")
	keyFieldCoordinate = attribute.Key("graphql.field.schema_coordinate")
	keyFieldPath       = attribute.Key("graphql.field.path")
	keyFieldDiscarded  = attribute.Key("graphql.field.discarded")

	keyBatchKind   = attribute.Key("graphql.batch.kind")
	keyBatchName   = attribute.Key("graphql.batch.name")
	keyBatchSize   = attribute.Key("graphql.batch.size")
	keyBatchFailed = attribute.Key("graphql.batch.failed_count")

	keyLoaderName      = attribute.Key("graphql.dataloader.name")
	keyLoaderBatchSize = attribute.Key("graphql.dataloader.batch.size")
)

// The values of graphql.processing.type, which tells the spans apart. The
// draft has no batch resolvers, so the value for them is of this package.
var (
	processingRequest = keyProcessingType.String("request")
	processingEvent   = keyProcessingType.String("subscription_event")
	processingResolve = keyProcessingType.String("resolve")
	processingLoader  = keyProcessingType.String("dataloader_batch")
	processingBatch   = keyProcessingType.String("batch_resolve")

	processingParse    = keyProcessingType.String("parse")
	processingValidate = keyProcessingType.String("validate")
	processingExecute  = keyProcessingType.String("execute")
)
