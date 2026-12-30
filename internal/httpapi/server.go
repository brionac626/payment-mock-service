package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

const ProblemContentType = "application/problem+json"

// ServerConfig configures the Echo HTTP server and security middleware.
type ServerConfig struct {
	ServiceVersion              string
	ProblemTypeBaseURL          string
	CORSAllowedOrigins          []string
	ConsoleAdminKey             string
	ConsoleAllowUnauthenticated bool
	Logger                      *slog.Logger
}

// HealthResponse matches OpenAPI HealthStatus schema.
type HealthResponse struct {
	Status  string            `json:"status"`
	Service string            `json:"service"`
	Version string            `json:"version"`
	Checks  map[string]string `json:"checks,omitempty"`
}

// NewServer builds and registers all routes on an Echo v4 instance.
func NewServer(svc *service.Service, st store.Store, reg *provider.Registry, cfg ServerConfig) *echo.Echo {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	probBase := strings.TrimRight(cfg.ProblemTypeBaseURL, "/")
	if probBase == "" {
		probBase = "https://payment-mock.local/problems"
	}

	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.HTTPErrorHandler = newHTTPErrorHandler(logger, probBase)

	e.Use(middleware.RequestID())
	e.Use(middleware.Recover())
	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: cfg.CORSAllowedOrigins,
		AllowMethods: []string{
			http.MethodGet,
			http.MethodHead,
			http.MethodPut,
			http.MethodPatch,
			http.MethodPost,
			http.MethodDelete,
			http.MethodOptions,
		},
		AllowHeaders: []string{
			echo.HeaderOrigin,
			echo.HeaderContentType,
			echo.HeaderAccept,
			echo.HeaderAuthorization,
			mockpay.HeaderAPIKey,
			mockpay.HeaderIdempotencyKey,
			"X-Console-Admin-Key",
			"X-Request-Id",
		},
		ExposeHeaders: []string{"X-Request-Id"},
	}))
	e.Use(middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogStatus:    true,
		LogURI:       true,
		LogMethod:    true,
		LogLatency:   true,
		LogRequestID: true,
		LogError:     true,
		LogValuesFunc: func(c echo.Context, v middleware.RequestLoggerValues) error {
			level := slog.LevelInfo
			if v.Status >= 500 {
				level = slog.LevelError
			} else if v.Status >= 400 {
				level = slog.LevelWarn
			}
			logger.Log(c.Request().Context(), level, "http request",
				"method", v.Method,
				"uri", v.URI,
				"status", v.Status,
				"latency_ms", v.Latency.Milliseconds(),
				"request_id", v.RequestID,
			)
			return nil
		},
	}))

	// Health probes
	e.GET("/healthz", func(c echo.Context) error {
		return c.JSON(http.StatusOK, HealthResponse{
			Status:  "ok",
			Service: "payment-mock-service",
			Version: cfg.ServiceVersion,
		})
	})
	e.GET("/readyz", func(c echo.Context) error {
		checks := map[string]string{
			"storage": "ok (" + st.DriverName() + ")",
		}
		if err := st.Ping(c.Request().Context()); err != nil {
			checks["storage"] = "error: " + err.Error()
			return c.JSON(http.StatusServiceUnavailable, HealthResponse{
				Status:  "degraded",
				Service: "payment-mock-service",
				Version: cfg.ServiceVersion,
				Checks:  checks,
			})
		}
		return c.JSON(http.StatusOK, HealthResponse{
			Status:  "ok",
			Service: "payment-mock-service",
			Version: cfg.ServiceVersion,
			Checks:  checks,
		})
	})

	h := &handler{svc: svc}
	h.registerMerchantRoutes(e)
	h.registerSimulatorRoutes(e)
	h.registerConsoleRoutes(e, cfg.ConsoleAdminKey, cfg.ConsoleAllowUnauthenticated)
	registerProviderRoutes(e, reg, svc)

	return e
}

type handler struct {
	svc *service.Service
}

func newHTTPErrorHandler(logger *slog.Logger, probBase string) echo.HTTPErrorHandler {
	return func(err error, c echo.Context) {
		if c.Response().Committed {
			return
		}
		traceID := c.Response().Header().Get(echo.HeaderXRequestID)
		if traceID == "" {
			traceID = c.Request().Header.Get(echo.HeaderXRequestID)
		}

		prob := mockpay.ProblemDetail{
			Type:     probBase + "/internal-error",
			Title:    http.StatusText(http.StatusInternalServerError),
			Status:   http.StatusInternalServerError,
			Detail:   "An unexpected internal error occurred.",
			Instance: c.Request().URL.Path,
			TraceID:  traceID,
		}

		var appErr *service.AppError
		var httpErr *echo.HTTPError
		switch {
		case errors.As(err, &appErr):
			prob.Type = probBase + "/" + appErr.Slug
			prob.Title = appErr.Title
			prob.Status = appErr.Status
			prob.Detail = appErr.Detail
		case errors.As(err, &httpErr):
			prob.Status = httpErr.Code
			prob.Title = http.StatusText(httpErr.Code)
			prob.Type = fmt.Sprintf("%s/http-%d", probBase, httpErr.Code)
			if msg, ok := httpErr.Message.(string); ok && msg != "" {
				prob.Detail = msg
			} else {
				prob.Detail = http.StatusText(httpErr.Code)
			}
		default:
			logger.Error("unhandled http error",
				"error", err,
				"path", c.Request().URL.Path,
				"method", c.Request().Method,
				"trace_id", traceID,
			)
		}

		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(prob.Status)
			return
		}
		c.Response().Header().Set(echo.HeaderContentType, ProblemContentType)
		if writeErr := c.JSON(prob.Status, prob); writeErr != nil {
			logger.Error("failed to write problem detail", "error", writeErr)
		}
	}
}

func toPaymentMethods(raw []string) []domain.PaymentMethod {
	if len(raw) == 0 {
		return nil
	}
	out := make([]domain.PaymentMethod, len(raw))
	for i, s := range raw {
		out[i] = domain.PaymentMethod(s)
	}
	return out
}
