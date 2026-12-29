package otelgql

import "go.opentelemetry.io/otel/attribute"

// The names that the released semantic conventions do not have. Those that
// the draft of the GraphQL conventions names are as it has them.
const (
	spanUnknownOperation  = "GraphQL Operation"
	spanSubscriptionEvent = "GraphQL Subscription Event"
	spanBatch             = "GraphQL Batch"

	eventError = "graphql.error"

	metricRequestDuration = "graphql.server.request.duration"
	metricEventDuration   = "graphql.server.subscription.event.duration"
	metricBatchDuration   = "graphql.batch.duration"
	metricBatchSize       = "graphql.batch.size"

	keyErrorCount   = attribute.Key("graphql.response.error_count")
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
)
