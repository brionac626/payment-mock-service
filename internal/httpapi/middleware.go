package httpapi

import (
	"crypto/subtle"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

const merchantCtxKey = "merchant"

func (h *handler) requireMerchantAPIKey() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			apiKey := c.Request().Header.Get(mockpay.HeaderAPIKey)
			m, err := h.svc.AuthenticateMerchant(c.Request().Context(), apiKey)
			if err != nil {
				return err
			}
			c.Set(merchantCtxKey, m)
			return next(c)
		}
	}
}

func merchantFromContext(c echo.Context) domain.Merchant {
	m, _ := c.Get(merchantCtxKey).(domain.Merchant)
	return m
}

func requireConsoleAuth(adminKey string, allowUnauth bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if adminKey == "" && allowUnauth {
				return next(c)
			}
			if adminKey == "" {
				return service.Unauthorized("console-auth-required", "Console 管理 API 未開放匿名存取")
			}
			got := strings.TrimSpace(c.Request().Header.Get("X-Console-Admin-Key"))
			if got == "" {
				auth := strings.TrimSpace(c.Request().Header.Get("Authorization"))
				if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
					got = strings.TrimSpace(auth[7:])
				}
			}
			if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(adminKey)) != 1 {
				return service.Unauthorized("invalid-console-key", "缺少或錯誤的 X-Console-Admin-Key")
			}
			return next(c)
		}
	}
}
