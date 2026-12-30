package otelgql

import (
	"strconv"
	"strings"

	"github.com/gql-go/graphql/gqlerrors"
	"github.com/gql-go/graphql/language/ast"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// maxErrorEvents is the most errors of a result that become events of a span.
const maxErrorEvents = 10

// kinds holds the error.type of each kind. In a result with errors of several
// kinds, the first one here names it.
var kinds = [...]struct {
	kind gqlerrors.Kind
	name string
}{
	{gqlerrors.KindPanic, "panic"},
	{gqlerrors.KindContext, "context"},
	{gqlerrors.KindSyntax, "syntax"},
	{gqlerrors.KindValidation, "validation"},
	{gqlerrors.KindOperation, "operation"},
	{gqlerrors.KindVariables, "variables"},
	{gqlerrors.KindResolver, "resolver"},
	{gqlerrors.KindExecution, "execution"},
}

// rankOf returns the position of kind in kinds, or its length for others.
func rankOf(kind gqlerrors.Kind) int {
	for i, k := range kinds {
		if k.kind == kind {
			return i
		}
	}
	return len(kinds)
}

func typeOf(rank int) attribute.KeyValue {
	if rank < len(kinds) {
		return semconv.ErrorTypeKey.String(kinds[rank].name)
	}
	return semconv.ErrorTypeOther
}

// resultErrorType returns the error.type of a result with errs, which does
// not depend on their order. unknown is the kind of the errors without one.
func resultErrorType(errs []gqlerrors.FormattedError, unknown gqlerrors.Kind) attribute.KeyValue {
	return typeOf(resultErrorRank(errs, unknown))
}

// resultErrorRank is the rank in kinds of the error.type of resultErrorType.
func resultErrorRank(errs []gqlerrors.FormattedError, unknown gqlerrors.Kind) int {
	rank := len(kinds)
	for i := range errs {
		rank = min(rank, rankOf(kindOf(&errs[i], unknown)))
	}
	return rank
}

func kindOf(err *gqlerrors.FormattedError, unknown gqlerrors.Kind) gqlerrors.Kind {
	if kind := err.Kind(); kind != gqlerrors.KindUnknown {
		return kind
	}
	return unknown
}

// resolverErrorType is the error.type of what a field or batch hook receives:
// an error that a resolver returned, unless the library gave it a kind. It
// calls no method of err, which is the application's and may panic.
func resolverErrorType(err error) attribute.KeyValue {
	return typeOf(resolverErrorRank(err))
}

// resolverErrorRank is the rank in kinds of the error.type of resolverErrorType.
func resolverErrorRank(err error) int {
	kind := gqlerrors.KindResolver
	if formatted, ok := err.(gqlerrors.FormattedError); ok {
		kind = kindOf(&formatted, kind)
	}
	return rankOf(kind)
}

// recordErrors marks the span of an operation as failed with errs, and adds an
// event for each of the first ones.
func (e *Extension) recordErrors(span trace.Span, errs []gqlerrors.FormattedError, unknown gqlerrors.Kind) {
	span.SetStatus(codes.Error, "")
	span.SetAttributes(resultErrorType(errs, unknown), keyErrorCount.Int(len(errs)))
	for i := range errs[:min(len(errs), maxErrorEvents)] {
		err := &errs[i]
		attrs := []attribute.KeyValue{typeOf(rankOf(kindOf(err, unknown)))}
		if rule := err.Rule(); rule != "" {
			attrs = append(attrs, keyErrorRule.String(rule))
		}
		if len(err.Path) > 0 {
			if name := fieldName(err); name != "" {
				attrs = append(attrs, keyFieldName.String(name))
			}
			if e.config.fieldPaths {
				attrs = append(attrs, keyFieldPath.String(pathString(err.Path)))
			}
		}
		if e.config.errorMessages {
			attrs = append(attrs, keyErrorMessage.String(err.Message))
		}
		span.AddEvent(eventError, trace.WithAttributes(attrs...))
	}
}

// fieldName returns the name in the schema of the field that err, an error with
// a path, belongs to, or "" when err does not tell.
func fieldName(err *gqlerrors.FormattedError) string {
	located, ok := err.OriginalError().(*gqlerrors.Error)
	if !ok || located == nil || len(located.Nodes) == 0 {
		return ""
	}
	field, ok := located.Nodes[0].(*ast.Field)
	if !ok || field == nil || field.Name == nil {
		return ""
	}
	return field.Name.Value
}

// recordFailure marks the span of a field or batch as failed with err.
func (e *Extension) recordFailure(span trace.Span, err error) {
	description := ""
	if e.config.errorMessages {
		description = messageOf(err)
	}
	span.SetStatus(codes.Error, description)
	span.SetAttributes(resolverErrorType(err))
}

// messageOf returns the message of err, or "" when its Error method panics.
func messageOf(err error) string {
	defer handlePanic("Error, of an error of a resolver,")
	return err.Error()
}

// pathString returns path in the form users[0].name.
func pathString(path []interface{}) string {
	var b strings.Builder
	for _, key := range path {
		switch key := key.(type) {
		case int:
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(key))
			b.WriteByte(']')
		case string:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(key)
		}
	}
	return b.String()
}
