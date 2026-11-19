package gfeature

import (
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

func injectTraceContext(request *http.Request) {
	otel.GetTextMapPropagator().Inject(
		request.Context(),
		propagation.HeaderCarrier(request.Header),
	)
}
