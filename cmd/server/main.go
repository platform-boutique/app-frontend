package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gorilla/mux"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"frontend/internal/obs"

	pb "frontend/genproto"
	pbi "frontend/genproto/inventory"
	pbm "frontend/genproto/mailbox"
	pbo "frontend/genproto/orders"
	pbu "frontend/genproto/users"
)

const (
	port            = "8080"
	defaultCurrency = "USD"
	cookieMaxAge    = 60 * 60 * 48

	cookiePrefix    = "shop_"
	cookieSessionID = cookiePrefix + "session-id"
	cookieCurrency  = cookiePrefix + "currency"
	cookieAuth      = cookiePrefix + "auth"
)

var (
	whitelistedCurrencies = map[string]bool{
		"USD": true,
		"EUR": true,
		"CAD": true,
		"JPY": true,
		"GBP": true,
		"TRY": true,
	}

	baseUrl = ""
)

type ctxKeySessionID struct{}

type frontendServer struct {
	productCatalogSvcAddr string
	productCatalogSvcConn *grpc.ClientConn

	currencySvcAddr string
	currencySvcConn *grpc.ClientConn
	currencyClient  pb.CurrencyServiceClient // nil = the client of currencySvcConn; a test double otherwise
	currency        ttlCache
	products        ttlCache // GetProduct for cart lines and recommendations, see product_cache.go

	cartSvcAddr string
	cartSvcConn *grpc.ClientConn

	recommendationSvcAddr string
	recommendationSvcConn *grpc.ClientConn

	checkoutSvcAddr string
	checkoutSvcConn *grpc.ClientConn

	shippingSvcAddr string
	shippingSvcConn *grpc.ClientConn

	adSvcAddr string
	adSvcConn *grpc.ClientConn

	// optional: nil when REVIEW_SERVICE_ADDR is set to an empty string (reviews off)
	reviewSvcAddr string
	reviewSvcConn *grpc.ClientConn
	reviews       pb.ReviewServiceClient

	// optional: nil when ORDER_SERVICE_ADDR is set to an empty string (order history and tracking off)
	orderSvcAddr string
	orderSvcConn *grpc.ClientConn
	orders       pbo.OrderServiceClient

	// optional: nil when USER_SERVICE_ADDR is set to an empty string (accounts off)
	userSvcAddr string
	userSvcConn *grpc.ClientConn
	users       pbu.UserServiceClient

	// optional: nil when INVENTORY_SERVICE_ADDR is set to an empty string (the catalogue's stock is used)
	inventorySvcAddr string
	inventorySvcConn *grpc.ClientConn
	inventory        pbi.InventoryServiceClient

	// optional: nil when EMAIL_SERVICE_ADDR is set to an empty string (the mailbox is off); it also needs the orders
	emailSvcAddr string
	emailSvcConn *grpc.ClientConn
	mailbox      pbm.MailboxServiceClient

	nav navCache
}

func main() {
	// `frontend healthcheck` is the container health probe: GET /healthz on the own port, exit 0 only for 200.
	// It runs before anything else so the probe starts no telemetry and writes no log line.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		baseUrl = os.Getenv("BASE_URL")
		os.Exit(healthcheck(listenPort(), os.Stdout))
	}

	log := logrus.New()

	// The env contract (OTEL_*, PYROSCOPE_ADDR), the JSON logs (LOG_LEVEL, trace_id/span_id), the OTLP
	// pipelines, Pyroscope, build_info and /metrics on :9090 (METRICS_PORT) live in internal/obs.
	initMetrics()
	o := obs.Start(context.Background(), obs.Options{Service: "frontend", Loggers: []*logrus.Logger{log}})
	defer o.Recover()
	defer o.Shutdown()
	startupFatal = o.Fatal

	// --- Browser RUM (Grafana Faro): validated first so a typo fails the start, not the first page ---
	faroCfg, err := faroSettingsFromEnv(os.Getenv)
	if err != nil {
		o.Fatal("invalid configuration", err)
	}
	faro = faroCfg
	if faro != nil {
		log.Infof("Faro RUM enabled: app %q version %q env %q, collector %s, session sample rate %v",
			faro.AppName, faro.AppVersion, faro.Env, faro.CollectorURL, faro.SampleRate)
	} else {
		log.Info("FARO_COLLECTOR_URL is empty: browser RUM (Faro) is off")
	}

	cspSetting, err = cspModeFromEnv(os.Getenv)
	if err != nil {
		o.Fatal("invalid configuration", err)
	}
	log.Infof("Content-Security-Policy mode: %s", cspSetting)

	// --- Service wiring ---
	svc := new(frontendServer)
	svc.products.configureForProducts()
	baseUrl = os.Getenv("BASE_URL")

	mustMapEnv(&svc.productCatalogSvcAddr, "PRODUCT_CATALOG_SERVICE_ADDR")
	mustMapEnv(&svc.currencySvcAddr, "CURRENCY_SERVICE_ADDR")
	mustMapEnv(&svc.cartSvcAddr, "CART_SERVICE_ADDR")
	mustMapEnv(&svc.recommendationSvcAddr, "RECOMMENDATION_SERVICE_ADDR")
	mustMapEnv(&svc.checkoutSvcAddr, "CHECKOUT_SERVICE_ADDR")
	mustMapEnv(&svc.shippingSvcAddr, "SHIPPING_SERVICE_ADDR")
	mustMapEnv(&svc.adSvcAddr, "AD_SERVICE_ADDR")

	mustConnGRPC(&svc.currencySvcConn, svc.currencySvcAddr)
	mustConnGRPC(&svc.productCatalogSvcConn, svc.productCatalogSvcAddr)
	mustConnGRPC(&svc.cartSvcConn, svc.cartSvcAddr)
	mustConnGRPC(&svc.recommendationSvcConn, svc.recommendationSvcAddr)
	mustConnGRPC(&svc.shippingSvcConn, svc.shippingSvcAddr)
	mustConnGRPC(&svc.checkoutSvcConn, svc.checkoutSvcAddr)
	mustConnGRPC(&svc.adSvcConn, svc.adSvcAddr)

	// review-service is optional: lazy connection, pages render without ratings while it is down
	if svc.reviewSvcAddr = reviewAddrFromEnv(); svc.reviewSvcAddr != "" {
		mustConnGRPC(&svc.reviewSvcConn, svc.reviewSvcAddr)
		svc.reviews = pb.NewReviewServiceClient(svc.reviewSvcConn)
	} else {
		log.Info("REVIEW_SERVICE_ADDR is empty: ratings and reviews are off")
	}

	// order-service is optional too: lazy connection, only /orders and /orders/{id} depend on it
	if svc.orderSvcAddr = ordersAddrFromEnv(); svc.orderSvcAddr != "" {
		mustConnGRPC(&svc.orderSvcConn, svc.orderSvcAddr)
		svc.orders = pbo.NewOrderServiceClient(svc.orderSvcConn)
		ordersEnabled = true
	} else {
		log.Info("ORDER_SERVICE_ADDR is empty: order history and tracking are off")
	}

	// user-service is optional as well: lazy connection, only the account pages and the identity of a request depend on it
	if svc.userSvcAddr = usersAddrFromEnv(); svc.userSvcAddr != "" {
		mustConnGRPC(&svc.userSvcConn, svc.userSvcAddr)
		svc.users = pbu.NewUserServiceClient(svc.userSvcConn)
		accountsEnabled = true
	} else {
		log.Info("USER_SERVICE_ADDR is empty: accounts are off")
	}

	// inventory-service is optional as well: lazy connection, without it (or while it is down) the catalogue's stock is shown
	if svc.inventorySvcAddr = inventoryAddrFromEnv(); svc.inventorySvcAddr != "" {
		mustConnGRPC(&svc.inventorySvcConn, svc.inventorySvcAddr)
		svc.inventory = pbi.NewInventoryServiceClient(svc.inventorySvcConn)
	} else {
		log.Info("INVENTORY_SERVICE_ADDR is empty: live stock is off, the catalogue's stock is used")
	}

	// email-service (the mailbox) is optional as well: lazy connection, only /emails and the links to it depend on it.
	// Which mails are the visitor's is told by order-service, so the mailbox needs the orders too.
	if svc.emailSvcAddr = emailAddrFromEnv(); svc.emailSvcAddr == "" {
		log.Info("EMAIL_SERVICE_ADDR is empty: the mailbox is off")
	} else if svc.orders == nil {
		log.Info("ORDER_SERVICE_ADDR is empty: the mailbox is off (it needs the orders to know whose mail is whose)")
	} else {
		mustConnGRPC(&svc.emailSvcConn, svc.emailSvcAddr)
		svc.mailbox = pbm.NewMailboxServiceClient(svc.emailSvcConn)
		mailboxEnabled = true
	}

	handler := newHandler(svc, log)

	srvPort := listenPort()
	addr := os.Getenv("LISTEN_ADDR")

	log.Infof("starting server on %s:%s", addr, srvPort)
	srv := &http.Server{
		Addr:         addr + ":" + srvPort,
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// SIGTERM/SIGINT: stop accepting, let in-flight requests finish (bounded by drainTimeout), then the
	// deferred o.Shutdown flushes telemetry (bounded at obs.DefaultShutdownTimeout), so an idle process is
	// gone well inside 10 s even when the collector is unreachable.
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSignals()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	select {
	case err := <-serveErr:
		o.Fatal("server error", err)
	case <-sigCtx.Done():
	}
	log.Info("shutdown signal received, draining")
	drainCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if err := srv.Shutdown(drainCtx); err != nil {
		log.WithError(err).Warn("drain timed out, closing remaining connections")
		_ = srv.Close()
	}
	log.Info("stopped")
}

// newHandler is the whole HTTP stack: the router with its metrics wrappers, then the middlewares
// (user, recovery, logging, session cookie) and the OTel server span outermost. A function so tests can run
// requests through exactly what main serves.
func newHandler(svc *frontendServer, log *logrus.Logger) http.Handler {
	r := mux.NewRouter()
	r.HandleFunc(baseUrl+"/", svc.homeHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/product/{id}", svc.productHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/product/{id}/reviews", svc.postReviewHandler).Methods(http.MethodPost)
	r.HandleFunc(baseUrl+"/cart", svc.viewCartHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/cart", svc.addToCartHandler).Methods(http.MethodPost)
	r.HandleFunc(baseUrl+"/cart/empty", svc.emptyCartHandler).Methods(http.MethodPost)
	r.HandleFunc(baseUrl+"/setCurrency", svc.setCurrencyHandler).Methods(http.MethodPost)
	r.HandleFunc(baseUrl+"/logout", svc.logoutHandler).Methods(http.MethodGet)
	svc.accountRoutes(r)
	r.HandleFunc(baseUrl+"/orders", svc.ordersHistoryHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/orders/{id}", svc.orderTrackingHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/emails", svc.emailsHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/emails/{id}", svc.emailHandler).Methods(http.MethodGet, http.MethodHead)
	r.HandleFunc(baseUrl+"/cart/checkout", svc.placeOrderHandler).Methods(http.MethodPost)
	r.HandleFunc(baseUrl+"/ads/{id}/click", svc.adClickHandler).Methods(http.MethodGet)
	static := newStaticServer(http.Dir("./static/"))
	r.PathPrefix(baseUrl + "/static/").Handler(http.StripPrefix(baseUrl+"/static/", static))
	r.Handle(baseUrl+"/favicon.ico", static.file("/favicon.svg")) // the logo; browsers ask for it when a page has no <link rel=icon>
	r.Handle(baseUrl+cspReportPath, &cspReporter{})               // browsers post CSP violation reports here (other methods: 405)
	r.HandleFunc(baseUrl+"/robots.txt", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "User-agent: *\nDisallow: /") })
	r.HandleFunc(baseUrl+"/_healthz", livenessHandler) // the original probe path (compose, e2e tests): same answer as /healthz
	r.HandleFunc(baseUrl+"/healthz", livenessHandler)
	r.HandleFunc(baseUrl+"/readyz", svc.readinessHandler)
	r.HandleFunc(baseUrl+"/version", versionHandler)
	r.HandleFunc(baseUrl+"/product-meta/{ids}", svc.getProductByID).Methods(http.MethodGet)

	// Wrap all routes with Prometheus metrics middleware
	wrapRoutes(r)

	var handler http.Handler = r
	handler = svc.withUser(handler)                                                              // who is asking: shop_auth cookie -> user-service GetSession
	handler = withCSP(handler)                                                                   // Content-Security-Policy (report-only by default) on pages
	handler = recoverPanics(handler)                                                             // a handler panic: one JSON line with the stack, a 500
	handler = &logHandler{log: log, next: handler}                                               // structured logging
	handler = ensureSessionID(handler)                                                           // session ID cookie
	handler = otelhttp.NewHandler(handler, "frontend", otelhttp.WithSpanNameFormatter(spanName)) // OTel tracing (see spanName)
	return handler
}

// drainTimeout is how long in-flight requests get after SIGTERM. The longest page is placing an order: session 1 s,
// PlaceOrder 15 s (checkoutTimeout), recommendations 6 s, navigation 1 s, 23 s in all when every step takes its whole
// bound (P1-10, section 4.2); 25 s leaves 2 s over, and no request lives past the 30 s WriteTimeout anyway. A pod
// without requests in flight is gone at once (Shutdown returns as soon as the connections are idle), so the 10 s of
// CODE-04 still holds for it. The pod's terminationGracePeriodSeconds must cover preStop, drain and flush: see
// docs/kubernetes.md and TestShutdownBudgets.
const drainTimeout = 25 * time.Second

// startupFatal logs a startup error as one JSON line and exits 1; main points it at obs.Fatal.
var startupFatal = func(msg string, err error) { logrus.WithError(err).Error(msg); os.Exit(1) }

func mustMapEnv(target *string, envKey string) {
	v := os.Getenv(envKey)
	if v == "" {
		startupFatal("invalid configuration", fmt.Errorf("environment variable %q not set", envKey))
	}
	*target = v
}

// mustConnGRPC creates a lazy client connection (no dial here); the deadline of each
// call is set where it is made, see rpc.go.
func mustConnGRPC(conn **grpc.ClientConn, addr string) {
	var err error
	*conn, err = grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
		grpc.WithChainUnaryInterceptor(obs.UnaryClientInterceptor()), // x-request-id to the next service's logs
	)
	if err != nil {
		startupFatal("grpc client", errors.Wrapf(err, "failed to connect %s", addr))
	}
}
