package httpapi

import (
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/ui"
)

func (h *handler) registerConsoleRoutes(e *echo.Echo, adminKey string, allowUnauth bool) {
	e.GET("/", func(c echo.Context) error {
		return c.Redirect(http.StatusFound, "/console")
	})
	e.GET("/console", func(c echo.Context) error {
		return c.HTML(http.StatusOK, ui.ConsoleHTML)
	})

	g := e.Group("/api/v1/console", requireConsoleAuth(adminKey, allowUnauth))
	g.GET("/overview", h.consoleOverview)
	g.GET("/sessions", h.consoleListSessions)
	g.GET("/sessions/:sessionId", h.consoleGetSessionDetail)
	g.POST("/sessions", h.consoleCreateSession)
	g.GET("/payouts", h.consoleListPayouts)
	g.GET("/payouts/:payoutId", h.consoleGetPayoutDetail)
	g.POST("/payouts", h.consoleCreatePayout)
	g.GET("/deliveries", h.consoleListDeliveries)
	g.GET("/deliveries/:deliveryId/attempts", h.consoleListDeliveryAttempts)
	g.POST("/deliveries/:deliveryId/replay", h.consoleReplayDelivery)
	g.GET("/merchants", h.consoleListMerchants)
	g.POST("/merchants", h.consoleCreateMerchant)
}

func (h *handler) consoleOverview(c echo.Context) error {
	stats, err := h.svc.GetOverview(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{
		"storageDriver": h.svc.DriverName(),
		"providers":     h.svc.ProviderNames(),
		"stats":         stats,
	})
}

func (h *handler) consoleListSessions(c echo.Context) error {
	page, _ := strconv.Atoi(c.QueryParam("page"))
	pageSize, _ := strconv.Atoi(c.QueryParam("pageSize"))
	resp, err := h.svc.ListSessions(c.Request().Context(), store.SessionFilter{
		MerchantID: c.QueryParam("merchantId"),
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

func (h *handler) consoleGetSessionDetail(c echo.Context) error {
	detail, err := h.svc.GetConsoleSessionDetail(c.Request().Context(), c.Param("sessionId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

type consoleCreateSessionReq struct {
	MerchantID            string              `json:"merchantId"`
	OrderID               string              `json:"orderId"`
	OrderNumber           string              `json:"orderNumber"`
	Amount                domain.Money        `json:"amount"`
	WebhookURL            string              `json:"webhookUrl"`
	ReturnURL             string              `json:"returnUrl"`
	ExpiresInSeconds      int                 `json:"expiresInSeconds"`
	CaptureMethod         string              `json:"captureMethod"`
	AllowedPaymentMethods []string            `json:"allowedPaymentMethods"`
	ProviderProfile       string              `json:"providerProfile"`
	Customer              domain.CustomerInfo `json:"customer"`
	Metadata              map[string]string   `json:"metadata"`
	FaultConfig           *domain.FaultConfig `json:"faultConfig"`
}

func (h *handler) consoleCreateSession(c echo.Context) error {
	var req consoleCreateSessionReq
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	if req.MerchantID == "" {
		req.MerchantID = "default"
	}
	merchants, err := h.svc.ListMerchants(c.Request().Context())
	if err != nil {
		return err
	}
	var target *domain.Merchant
	for i := range merchants {
		if merchants[i].ID == req.MerchantID {
			target = &merchants[i]
			break
		}
	}
	if target == nil {
		return service.NotFound("merchant-not-found", "找不到指定的商戶："+req.MerchantID)
	}
	sess, err := h.svc.CreateSession(c.Request().Context(), *target, service.CreateSessionInput{
		OrderID:               req.OrderID,
		OrderNumber:           req.OrderNumber,
		Amount:                req.Amount,
		WebhookURL:            req.WebhookURL,
		ReturnURL:             req.ReturnURL,
		ExpiresInSeconds:      req.ExpiresInSeconds,
		CaptureMethod:         domain.CaptureMethod(req.CaptureMethod),
		AllowedPaymentMethods: toPaymentMethods(req.AllowedPaymentMethods),
		ProviderProfile:       req.ProviderProfile,
		Customer:              req.Customer,
		Metadata:              req.Metadata,
		FaultConfig:           req.FaultConfig,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, sess)
}

func (h *handler) consoleListPayouts(c echo.Context) error {
	page, _ := strconv.Atoi(c.QueryParam("page"))
	pageSize, _ := strconv.Atoi(c.QueryParam("pageSize"))
	resp, err := h.svc.ListPayouts(c.Request().Context(), store.PayoutFilter{
		MerchantID:     c.QueryParam("merchantId"),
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

func (h *handler) consoleGetPayoutDetail(c echo.Context) error {
	detail, err := h.svc.GetConsolePayoutDetail(c.Request().Context(), c.Param("payoutId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, detail)
}

type consoleCreatePayoutReq struct {
	MerchantID      string                   `json:"merchantId"`
	ReferenceID     string                   `json:"referenceId"`
	OrderNumber     string                   `json:"orderNumber"`
	Amount          domain.Money             `json:"amount"`
	Destination     domain.PayoutDestination `json:"destination"`
	WebhookURL      string                   `json:"webhookUrl"`
	ProviderProfile string                   `json:"providerProfile"`
	Metadata        map[string]string        `json:"metadata"`
	FaultConfig     *domain.FaultConfig      `json:"faultConfig"`
}

func (h *handler) consoleCreatePayout(c echo.Context) error {
	var req consoleCreatePayoutReq
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	if req.MerchantID == "" {
		req.MerchantID = "default"
	}
	merchants, err := h.svc.ListMerchants(c.Request().Context())
	if err != nil {
		return err
	}
	var target *domain.Merchant
	for i := range merchants {
		if merchants[i].ID == req.MerchantID {
			target = &merchants[i]
			break
		}
	}
	if target == nil {
		return service.NotFound("merchant-not-found", "找不到指定的商戶："+req.MerchantID)
	}
	payout, err := h.svc.CreatePayout(c.Request().Context(), *target, service.CreatePayoutInput{
		ReferenceID:     req.ReferenceID,
		OrderNumber:     req.OrderNumber,
		Amount:          req.Amount,
		Destination:     req.Destination,
		WebhookURL:      req.WebhookURL,
		ProviderProfile: req.ProviderProfile,
		Metadata:        req.Metadata,
		FaultConfig:     req.FaultConfig,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, payout)
}

func (h *handler) consoleListDeliveries(c echo.Context) error {
	page, _ := strconv.Atoi(c.QueryParam("page"))
	pageSize, _ := strconv.Atoi(c.QueryParam("pageSize"))
	resp, err := h.svc.ListDeliveries(c.Request().Context(), store.DeliveryFilter{
		MerchantID: c.QueryParam("merchantId"),
		SessionID:  c.QueryParam("sessionId"),
		PayoutID:   c.QueryParam("payoutId"),
		Status:     c.QueryParam("status"),
		EventType:  c.QueryParam("eventType"),
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *handler) consoleListDeliveryAttempts(c echo.Context) error {
	atts, err := h.svc.ListDeliveryAttempts(c.Request().Context(), c.Param("deliveryId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, atts)
}

func (h *handler) consoleReplayDelivery(c echo.Context) error {
	dlv, err := h.svc.ReplayDelivery(c.Request().Context(), c.Param("deliveryId"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, dlv)
}

func (h *handler) consoleListMerchants(c echo.Context) error {
	merchants, err := h.svc.ListMerchants(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, merchants)
}

type consoleCreateMerchantReq struct {
	ID                string                  `json:"id"`
	DisplayName       string                  `json:"displayName"`
	APIKey            string                  `json:"apiKey"`
	WebhookSecret     string                  `json:"webhookSecret"`
	DefaultWebhookURL string                  `json:"defaultWebhookUrl"`
	DefaultReturnURL  string                  `json:"defaultReturnUrl"`
	DefaultCurrency   string                  `json:"defaultCurrency"`
	ProviderProfile   string                  `json:"providerProfile"`
	Branding          domain.MerchantBranding `json:"branding"`
	DefaultFault      domain.FaultConfig      `json:"faultConfig"`
}

func (h *handler) consoleCreateMerchant(c echo.Context) error {
	var req consoleCreateMerchantReq
	if err := c.Bind(&req); err != nil {
		return service.ValidationError("請求 JSON 格式不正確")
	}
	resp, err := h.svc.CreateMerchant(c.Request().Context(), service.CreateMerchantInput{
		ID:                req.ID,
		DisplayName:       req.DisplayName,
		APIKey:            req.APIKey,
		WebhookSecret:     req.WebhookSecret,
		DefaultWebhookURL: req.DefaultWebhookURL,
		DefaultReturnURL:  req.DefaultReturnURL,
		DefaultCurrency:   req.DefaultCurrency,
		ProviderProfile:   req.ProviderProfile,
		Branding:          req.Branding,
		DefaultFault:      req.DefaultFault,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, resp)
}
