package httpapi

import (
	httprelease "github.com/kungrem23/pulse-backend/internal/transport/http/release"
	"log/slog"
	"net/http"

	"github.com/kungrem23/pulse-backend/internal/app/adminauth"
	appauth "github.com/kungrem23/pulse-backend/internal/app/auth"
	appchat "github.com/kungrem23/pulse-backend/internal/app/chat"
	appdiscovery "github.com/kungrem23/pulse-backend/internal/app/discovery"
	appmatching "github.com/kungrem23/pulse-backend/internal/app/matching"
	appmedia "github.com/kungrem23/pulse-backend/internal/app/media"
	appmoderation "github.com/kungrem23/pulse-backend/internal/app/moderation"
	appprofile "github.com/kungrem23/pulse-backend/internal/app/profile"
	httpauth "github.com/kungrem23/pulse-backend/internal/transport/http/auth"
	httpchat "github.com/kungrem23/pulse-backend/internal/transport/http/chat"
	httpdiscovery "github.com/kungrem23/pulse-backend/internal/transport/http/discovery"
	"github.com/kungrem23/pulse-backend/internal/transport/http/health"
	httpmatching "github.com/kungrem23/pulse-backend/internal/transport/http/matching"
	httpmedia "github.com/kungrem23/pulse-backend/internal/transport/http/media"
	"github.com/kungrem23/pulse-backend/internal/transport/http/middleware"
	httpmoderation "github.com/kungrem23/pulse-backend/internal/transport/http/moderation"
	httpprofile "github.com/kungrem23/pulse-backend/internal/transport/http/profile"
)

// Dependencies содержит зависимости всех HTTP-обработчиков. Конкретные
// реализации собираются в cmd/api, а не создаются внутри transport-слоя.
type Dependencies struct {
	Release         *httprelease.Handler
	Likes           appdiscovery.Service
	Logger          *slog.Logger
	Database        health.Pinger
	PhotoStore      health.Pinger
	Auth            appauth.Service
	AdminAuth       adminauth.Service
	Profile         appprofile.Service
	Media           appmedia.Service
	Discovery       appdiscovery.Service
	Matching        appmatching.Service
	Chat            appchat.Service
	Moderation      appmoderation.Service
	CORSOrigins     []string
	AuthRateLimiter *middleware.RateLimiter
}

func NewRouter(deps Dependencies) http.Handler {
	mux := http.NewServeMux()
	metrics := middleware.NewMetrics()

	var authenticator middleware.Authenticator
	if deps.Auth != nil {
		authenticator = deps.Auth
	}
	requireUser := middleware.RequireUser(authenticator)

	health.RegisterRoutes(mux, health.NewHandler(deps.Database, deps.PhotoStore))
	mux.Handle("GET /metrics", metrics)

	supportAuth := requireUser
	if deps.Release != nil {
		supportAuth = func(next http.Handler) http.Handler { return deps.Release.Require("user", next) }
	}
	httpauth.RegisterRoutes(mux, httpauth.NewHandler(deps.Auth, deps.AdminAuth), supportAuth)
	httpprofile.RegisterRoutes(mux, httpprofile.NewHandler(deps.Profile), requireUser)
	httpmedia.RegisterRoutes(mux, httpmedia.NewHandler(deps.Media), requireUser)
	httpdiscovery.RegisterRoutes(mux, httpdiscovery.NewHandler(deps.Discovery), requireUser)
	if deps.Release == nil {
		httpmatching.RegisterRoutes(mux, httpmatching.NewHandler(deps.Matching), requireUser)
		httpchat.RegisterRoutes(mux, httpchat.NewHandler(deps.Chat), requireUser)
		httpmoderation.RegisterRoutes(mux, httpmoderation.NewHandler(deps.Moderation), requireUser)
	} else {
		mux.Handle("POST /api/v1/swipes", requireUser(http.HandlerFunc(httpmatching.NewHandler(deps.Matching).Swipe)))
		mux.Handle("GET /api/v1/matches", requireUser(http.HandlerFunc(httpmatching.NewHandler(deps.Matching).List)))
		mux.Handle("GET /api/v1/likes", requireUser(http.HandlerFunc(httpdiscovery.NewHandler(deps.Likes).Feed)))
		deps.Release.Register(mux)
	}

	var handler http.Handler = middleware.JSONErrors(mux)
	if deps.AuthRateLimiter != nil {
		handler = deps.AuthRateLimiter.LimitRoutes(handler,
			"POST /api/v1/auth/register", "POST /api/v1/auth/login",
			"POST /api/v1/auth/refresh", "POST /api/v1/admin/auth/login", "POST /api/v1/admin/auth/refresh")
	}
	handler = middleware.CORS(deps.CORSOrigins)(handler)
	return middleware.RequestID(middleware.Recover(
		deps.Logger,
		metrics.Count(middleware.Logging(deps.Logger, handler)),
	))
}
