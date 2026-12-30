package httpapi

import (
	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/provider"
)

func registerProviderRoutes(e *echo.Echo, reg *provider.Registry, facade provider.ServiceFacade) {
	for _, name := range reg.Names() {
		prof, ok := reg.Get(name)
		if !ok {
			continue
		}
		group := e.Group("/providers/" + name)
		prof.RegisterRoutes(group, facade)
	}
}
