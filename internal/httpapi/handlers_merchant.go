package httpapi

import (
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

func (h *handler) registerMerchantRoutes(e *echo.Echo) {
	merchant := e.Group("/api/v1", h.requireMerchantAPIKey())
	merchant.POST("/sessions", h.createSession)
	merchant.GET("/sessions", h.listSessions)
	merchant.GET("/sessions/:sessionId", h.getSession)
	merchant.POST("/sessions/:sessionId/capture", h.captureSession)
	merchant.POST("/sessions/:sessionId/void", h.voidSession)
	merchant.POST("/refunds", h.createRefund)
	merchant.POST("/payouts", h.createPayout)
	merchant.GET("/payouts", h.listPayouts)
	merchant.GET("/payouts/:payoutId", h.getPayout)
}

func (h *handler) createSession(c echo.Context) error {
	var req mockpay.CreateSessionRequest
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	var cust domain.CustomerInfo
	if req.Customer != nil {
		cust = domain.CustomerInfo{
			Name:  req.Customer.Name,
			Email: req.Customer.Email,
			Phone: req.Customer.Phone,
		}
	}
	var fault *domain.FaultConfig
	if req.FaultConfig != nil {
		f := domain.FaultConfig{
			WebhookDelayMs:         req.FaultConfig.WebhookDelayMs,
			CorruptSignature:       req.FaultConfig.CorruptSignature,
			DuplicateDeliveryCount: req.FaultConfig.DuplicateDeliveryCount,
			AutoOutcome:            req.FaultConfig.AutoOutcome,
			AutoOutcomeDelayMs:     req.FaultConfig.AutoOutcomeDelayMs,
		}
		fault = &f
	}
	m := merchantFromContext(c)
	sess, err := h.svc.CreateSession(c.Request().Context(), m, service.CreateSessionInput{
		IdempotencyKey:        c.Request().Header.Get(mockpay.HeaderIdempotencyKey),
		OrderID:               req.OrderID,
		OrderNumber:           req.OrderNumber,
		Amount:                domain.Money{AmountMinor: req.Amount.AmountMinor, Currency: req.Amount.Currency},
		WebhookURL:            req.WebhookURL,
		ReturnURL:             req.ReturnURL,
		ExpiresInSeconds:      req.ExpiresInSeconds,
		CaptureMethod:         domain.CaptureMethod(req.CaptureMethod),
		AllowedPaymentMethods: toPaymentMethods(req.AllowedPaymentMethods),
		ProviderProfile:       req.ProviderProfile,
		Customer:              cust,
		Metadata:              req.Metadata,
		FaultConfig:           fault,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, sess)
}

func (h *handler) listSessions(c echo.Context) error {
	m := merchantFromContext(c)
	page, _ := strconv.Atoi(c.QueryParam("page"))
	pageSize, _ := strconv.Atoi(c.QueryParam("pageSize"))
	resp, err := h.svc.ListSessions(c.Request().Context(), store.SessionFilter{
		MerchantID: m.ID,
		Status:     c.QueryParam("status"),
		OrderQuery: c.QueryParam("orderQuery"),
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *handler) getSession(c echo.Context) error {
	m := merchantFromContext(c)
	sess, err := h.svc.GetSessionForMerchant(c.Request().Context(), m.ID, c.Param("sessionId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sess)
}

func (h *handler) captureSession(c echo.Context) error {
	var req mockpay.CaptureRequest
	if c.Request().ContentLength > 0 {
		if err := c.Bind(&req); err != nil {
			return service.ValidationError("請求 JSON 格式不正確")
		}
	}
	var amt *domain.Money
	if req.Amount != nil {
		a := domain.Money{AmountMinor: req.Amount.AmountMinor, Currency: req.Amount.Currency}
		amt = &a
	}
	m := merchantFromContext(c)
	sess, err := h.svc.CaptureSession(c.Request().Context(), m.ID, c.Param("sessionId"), amt)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sess)
}

func (h *handler) voidSession(c echo.Context) error {
	m := merchantFromContext(c)
	sess, err := h.svc.VoidSession(c.Request().Context(), m.ID, c.Param("sessionId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, sess)
}

func (h *handler) createRefund(c echo.Context) error {
	var req mockpay.RefundRequest
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	m := merchantFromContext(c)
	rec, err := h.svc.CreateRefund(c.Request().Context(), m.ID, service.RefundInput{
		SessionID:       req.SessionID,
		Amount:          domain.Money{AmountMinor: req.Amount.AmountMinor, Currency: req.Amount.Currency},
		Reason:          req.Reason,
		SimulateFailure: req.SimulateFailure,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, rec)
}

func (h *handler) createPayout(c echo.Context) error {
	var req mockpay.CreatePayoutRequest
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	var fault *domain.FaultConfig
	if req.FaultConfig != nil {
		f := domain.FaultConfig{
			WebhookDelayMs:         req.FaultConfig.WebhookDelayMs,
			CorruptSignature:       req.FaultConfig.CorruptSignature,
			DuplicateDeliveryCount: req.FaultConfig.DuplicateDeliveryCount,
			AutoOutcome:            req.FaultConfig.AutoOutcome,
			AutoOutcomeDelayMs:     req.FaultConfig.AutoOutcomeDelayMs,
		}
		fault = &f
	}
	m := merchantFromContext(c)
	payout, err := h.svc.CreatePayout(c.Request().Context(), m, service.CreatePayoutInput{
		IdempotencyKey:  c.Request().Header.Get(mockpay.HeaderIdempotencyKey),
		ReferenceID:     req.ReferenceID,
		OrderNumber:     req.OrderNumber,
		Amount:          domain.Money{AmountMinor: req.Amount.AmountMinor, Currency: req.Amount.Currency},
		Destination:     domain.PayoutDestination{Type: req.Destination.Type, Label: req.Destination.Label},
		WebhookURL:      req.WebhookURL,
		ProviderProfile: req.ProviderProfile,
		Metadata:        req.Metadata,
		FaultConfig:     fault,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, payout)
}

func (h *handler) listPayouts(c echo.Context) error {
	m := merchantFromContext(c)
	page, _ := strconv.Atoi(c.QueryParam("page"))
	pageSize, _ := strconv.Atoi(c.QueryParam("pageSize"))
	resp, err := h.svc.ListPayouts(c.Request().Context(), store.PayoutFilter{
		MerchantID:     m.ID,
		Status:         c.QueryParam("status"),
		ReferenceQuery: c.QueryParam("referenceQuery"),
		Page:           page,
		PageSize:       pageSize,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *handler) getPayout(c echo.Context) error {
	m := merchantFromContext(c)
	payout, err := h.svc.GetPayoutForMerchant(c.Request().Context(), m.ID, c.Param("payoutId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, payout)
}
