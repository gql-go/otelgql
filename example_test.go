package otelgql_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/gql-go/graphql"
	"github.com/gql-go/otelgql"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// The extension is given to the schema, and records a span for each request.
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

// booksSchema returns the schema of the other examples, with extension as its
// only extension: a list of books, whose title is read from a struct and whose
// number of reviews has a resolver.
func booksSchema(extension *otelgql.Extension) graphql.Schema {
	type book struct {
		Title string `json:"title"`
	}
	bookType := graphql.NewObject(graphql.ObjectConfig{Name: "Book", Fields: graphql.Fields{
		"title": {Type: graphql.String},
		"reviews": {Type: graphql.Int, Resolve: func(graphql.ResolveParams) (interface{}, error) {
			return 3, nil
		}},
	}})
	schema, err := graphql.NewSchema(graphql.SchemaConfig{
		Query: graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: graphql.Fields{
			"books": {
				Type: graphql.NewList(bookType),
				Args: graphql.FieldConfigArgument{"title": {Type: graphql.String}, "first": {Type: graphql.Int}},
				Resolve: func(graphql.ResolveParams) (interface{}, error) {
					return []book{{Title: "Kindred"}}, nil
				},
			},
		}}),
		Extensions: []graphql.Extension{extension},
	})
	if err != nil {
		panic(err)
	}
	return schema
}

// recorder returns a tracer provider and the exporter that keeps its spans, in
// the order they end: that of an operation is the last one.
func recorder() (*sdktrace.TracerProvider, *tracetest.InMemoryExporter) {
	exporter := tracetest.NewInMemoryExporter()
	return sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)), exporter
}

// attributeOf returns the value of an attribute of a span, or "".
func attributeOf(span tracetest.SpanStub, key string) string {
	for _, attr := range span.Attributes {
		if string(attr.Key) == key {
			return attr.Value.String()
		}
	}
	return ""
}

// The text of a request is recorded without the values that the client wrote
// in it.
func ExampleWithDocument() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithDocument(nil),
	))

	graphql.Do(graphql.Params{
		Schema:        schema,
		RequestString: `{ books(title: "a title that a user typed", first: 10) { title } }`,
	})

	operation := exporter.GetSpans()[0]
	fmt.Println(attributeOf(operation, "graphql.document"))
	// Output:
	// query {
	//   books(title: "", first: 0) {
	//     title
	//   }
	// }
}

// A function decides what is recorded of the text as sent.
func ExampleWithDocument_function() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithDocument(func(document string) string {
			return fmt.Sprint(len(document), " bytes")
		}),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title } }`})

	operation := exporter.GetSpans()[0]
	fmt.Println(attributeOf(operation, "graphql.document"))
	// Output:
	// 19 bytes
}

// The hash of the text of a request as sent, which is the one that persisted
// queries use.
func ExampleWithDocumentHash() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithDocumentHash(),
	))

	const request = `{ books { title } }`
	graphql.Do(graphql.Params{Schema: schema, RequestString: request})

	operation := exporter.GetSpans()[0]
	sum := sha256.Sum256([]byte(request))
	fmt.Println(attributeOf(operation, "graphql.document.hash"))
	fmt.Println(attributeOf(operation, "graphql.document.hash") == "sha256:"+hex.EncodeToString(sum[:]))
	// Output:
	// sha256:39047b30209bfc1671f9c980c85fed564c383f8cad503dbd1aa2fa350cb9e778
	// true
}

// Two requests of one operation, with other values, aliases and layout, have
// the same signature and different hashes.
func ExampleWithOperationSignature() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithOperationSignature(),
		otelgql.WithDocumentHash(),
	))

	graphql.Do(graphql.Params{
		Schema:        schema,
		RequestString: `query Search { books(title: "dune", first: 10) { title reviews } }`,
	})
	graphql.Do(graphql.Params{
		Schema:        schema,
		RequestString: "query Search {\n  found: books(first: 3, title: \"kindred\") { reviews title }\n}",
	})

	for _, operation := range exporter.GetSpans() {
		fmt.Println(attributeOf(operation, "graphql.operation.signature"))
		fmt.Println(attributeOf(operation, "graphql.document.hash")[:15])
	}
	// Output:
	// query Search{books(first:0,title:""){reviews title}}
	// sha256:1fbdc2ce
	// query Search{books(first:0,title:""){reviews title}}
	// sha256:982b2dec
}

// A span for each field that has a resolver of its own, in the order they end:
// that of a field covers its resolver, and Book.title, which only reads a
// value, has none.
func ExampleWithFieldSpans() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithFieldSpans(nil),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title reviews } }`})

	for _, span := range exporter.GetSpans() {
		fmt.Println(span.Name)
	}
	// Output:
	// Query.books
	// Book.reviews
	// query
}

// A filter chooses the fields: here every field but one, those without a
// resolver included.
func ExampleWithFieldSpans_filter() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithFieldSpans(func(info *graphql.ResolveInfo) bool {
			return info.FieldName != "reviews"
		}),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title reviews } }`})

	for _, span := range exporter.GetSpans() {
		fmt.Println(span.Name)
	}
	// Output:
	// Query.books
	// Book.title
	// query
}

// Only the fields of the first level of the result have a span.
func ExampleWithFieldDepth() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithFieldSpans(nil),
		otelgql.WithFieldDepth(1),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title reviews } }`})

	for _, span := range exporter.GetSpans() {
		fmt.Println(span.Name)
	}
	// Output:
	// Query.books
	// query
}

// The parsing and the validation of the document, below the span of the
// operation.
func ExampleWithPhases() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithPhases(),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title } }`})

	spans := exporter.GetSpans()
	operation := spans[len(spans)-1]
	for _, span := range spans {
		child := span.Parent.SpanID() == operation.SpanContext.SpanID()
		fmt.Println(span.Name, "/", attributeOf(span, "graphql.processing.type"), "/ child of the operation:", child)
	}
	// Output:
	// GraphQL Document Parsing / parse / child of the operation: true
	// GraphQL Document Validation / validate / child of the operation: true
	// query / request / child of the operation: false
}

// Attributes that the application keeps in the context of the request.
func ExampleWithOperationAttributes() {
	type tenantKey struct{}

	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithOperationAttributes(func(ctx context.Context, operation graphql.OperationInfo) []attribute.KeyValue {
			tenant, _ := ctx.Value(tenantKey{}).(string)
			return []attribute.KeyValue{attribute.String("app.tenant", tenant)}
		}),
	))

	graphql.Do(graphql.Params{
		Schema:        schema,
		RequestString: `query Catalogue { books { title } }`,
		Context:       context.WithValue(context.Background(), tenantKey{}, "acme"),
	})

	operation := exporter.GetSpans()[0]
	fmt.Println(attributeOf(operation, "app.tenant"), attributeOf(operation, "graphql.operation.name"))
	// Output:
	// acme Catalogue
}

// For a server that knows its operations: their names in the names of spans.
func ExampleWithOperationNameInSpanName() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithOperationNameInSpanName(),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `query Catalogue { books { title } }`})

	fmt.Println(exporter.GetSpans()[0].Name)
	// Output:
	// query Catalogue
}

// The span of an operation as the server span, when nothing else records the
// request.
func ExampleWithSpanKind() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithSpanKind(trace.SpanKindServer),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { title } }`})

	fmt.Println(exporter.GetSpans()[0].SpanKind)
	// Output:
	// server
}

// A request that fails has the type of its error, and an event for each error,
// with its message when asked for.
func ExampleWithErrorMessages() {
	provider, exporter := recorder()
	schema := booksSchema(otelgql.New(otelgql.WithTracerProvider(provider),
		otelgql.WithErrorMessages(),
	))

	graphql.Do(graphql.Params{Schema: schema, RequestString: `{ books { isbn pages } }`})

	operation := exporter.GetSpans()[0]
	fmt.Println(operation.Name, "/", attributeOf(operation, "error.type"), "/", attributeOf(operation, "graphql.error.count"), "errors")
	for _, event := range operation.Events {
		for _, attr := range event.Attributes {
			fmt.Println(event.Name, ":", attr.Key, "=", strings.Split(attr.Value.AsString(), ".")[0])
		}
	}
	// Output:
	// GraphQL Operation / validation / 2 errors
	// graphql.error : error.type = validation
	// graphql.error : graphql.error.rule = FieldsOnCorrectTypeRule
	// graphql.error : graphql.error.message = Cannot query field "isbn" on type "Book"
	// graphql.error : error.type = validation
	// graphql.error : graphql.error.rule = FieldsOnCorrectTypeRule
	// graphql.error : graphql.error.message = Cannot query field "pages" on type "Book"
}
