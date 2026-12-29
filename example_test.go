package otelgql_test

import (
	"context"
	"fmt"

	"github.com/gql-go/graphql"
	"github.com/gql-go/otelgql"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func ExampleNew() {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))

	schema, err := graphql.NewSchema(graphql.SchemaConfig{
		Query: graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
			"hello": {Type: graphql.String, Resolve: func(graphql.ResolveParams) (interface{}, error) {
				return "world", nil
			}},
		}}),
		Extensions: []graphql.Extension{otelgql.New(otelgql.WithTracerProvider(provider))},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	graphql.Do(graphql.Params{Schema: schema, RequestString: "query Greet { hello }", Context: context.Background()})

	for _, span := range exporter.GetSpans() {
		fmt.Println(span.Name)
		for _, attr := range span.Attributes {
			fmt.Println(attr.Key, "=", attr.Value.AsString())
		}
	}
	// Output:
	// query
	// graphql.operation.type = query
	// graphql.operation.name = Greet
	// graphql.processing.type = request
}
