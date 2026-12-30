package httpapi

import (
	"encoding/json"
	"html/template"
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/ui"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

var checkoutTmpl = template.Must(template.New("checkout").Parse(ui.CheckoutHTML))

func (h *handler) registerSimulatorRoutes(e *echo.Echo) {
	e.GET("/checkout/:sessionId", h.renderCheckoutPage)
	e.POST("/api/v1/sessions/:sessionId/simulate", h.simulate)
	e.POST("/api/v1/payouts/:payoutId/simulate", h.simulatePayout)
}

func (h *handler) simulate(c echo.Context) error {
	var req mockpay.SimulateRequest
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	resp, err := h.svc.Simulate(c.Request().Context(), c.Param("sessionId"), service.SimulateInput{
		Action:                 req.Action,
		PaymentMethod:          domain.PaymentMethod(req.PaymentMethod),
		FailureCode:            req.FailureCode,
		FailureReason:          req.FailureReason,
		DelayMs:                req.DelayMs,
		CorruptSignature:       req.CorruptSignature,
		DuplicateDeliveryCount: req.DuplicateDeliveryCount,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *handler) simulatePayout(c echo.Context) error {
	var req mockpay.SimulatePayoutRequest
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	resp, err := h.svc.SimulatePayout(c.Request().Context(), c.Param("payoutId"), service.SimulatePayoutInput{
		Action:                 req.Action,
		FailureCode:            req.FailureCode,
		FailureReason:          req.FailureReason,
		DelayMs:                req.DelayMs,
		CorruptSignature:       req.CorruptSignature,
		DuplicateDeliveryCount: req.DuplicateDeliveryCount,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, resp)
}

type checkoutViewData struct {
	Session       service.SessionDTO
	BrandName     string
	AccentColor   template.CSS
	LogoURL       string
	FooterNote    string
	BadgeClass    string
	StatusIcon    string
	AllowCard     bool
	AllowATM      bool
	AllowCVS      bool
	AllowWallet   bool
	SessionIDJSON template.JS
	StatusJSON    template.JS
}

func (h *handler) renderCheckoutPage(c echo.Context) error {
	sess, merchant, err := h.svc.GetSessionAndMerchant(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}

	badgeClass := "warn"
	statusIcon := "○"
	switch domain.SessionStatus(sess.Status) {
	case domain.StatusSucceeded:
		badgeClass = "ok"
		statusIcon = "✓"
	case domain.StatusFailed, domain.StatusExpired, domain.StatusVoided:
		badgeClass = "err"
		statusIcon = "✕"
	case domain.StatusRefunded, domain.StatusPartiallyRefunded:
		badgeClass = "warn"
		statusIcon = "↻"
	}

	accent := "#0e7490"
	if merchant.Branding.AccentColor != "" && domain.ValidateHexColor(merchant.Branding.AccentColor) == nil {
		accent = merchant.Branding.AccentColor
	}
	logo := ""
	if merchant.Branding.LogoURL != "" && domain.ValidateHTTPURL(merchant.Branding.LogoURL) == nil {
		logo = merchant.Branding.LogoURL
	}
	brandName := merchant.Branding.DisplayName
	if brandName == "" {
		brandName = merchant.DisplayName
	}
	footer := merchant.Branding.FooterNote
	if footer == "" {
		footer = "僅供開發與 Demo 測試使用"
	}

	allow := map[string]bool{}
	for _, m := range sess.AllowedPaymentMethods {
		allow[m] = true
	}
	if len(allow) == 0 {
		allow["card"] = true
	}

	idJSON, _ := json.Marshal(sess.SessionID)
	stJSON, _ := json.Marshal(sess.Status)

	c.Response().Header().Set(echo.HeaderContentType, echo.MIMETextHTMLCharsetUTF8)
	c.Response().WriteHeader(http.StatusOK)
	return checkoutTmpl.Execute(c.Response().Writer, checkoutViewData{
		Session:       sess,
		BrandName:     brandName,
		AccentColor:   template.CSS(accent),
		LogoURL:       logo,
		FooterNote:    footer,
		BadgeClass:    badgeClass,
		StatusIcon:    statusIcon,
		AllowCard:     allow["card"],
		AllowATM:      allow["atm"],
		AllowCVS:      allow["cvs"],
		AllowWallet:   allow["wallet"],
		SessionIDJSON: template.JS(idJSON),
		StatusJSON:    template.JS(stJSON),
	})
}
