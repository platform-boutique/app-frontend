# frontend

The HTTP web storefront for the platform-demo e-commerce platform. It serves server-rendered HTML pages and static assets, keeps a session cookie per visitor, and fans out to seven backend gRPC services (plus the optional `review-service`) to build every page. It is the **only** component users (and ingress) talk to directly; everything else is internal.

Part of the [platform-demo](https://github.com/platform-boutique) platform — microservices, observability (LGTM stack), GitOps (Argo CD), policy enforcement (Kyverno), infrastructure provisioning (Crossplane) and an internal developer portal (Backstage). See the master `README.md` in the platform-demo root for the whole-system view.

## At a glance

| | |
|---|---|
| **Language / runtime** | Go 1.26 (`gorilla/mux`, `html/template`), static binary |
| **Image** | `mladenovskistefan/frontend` |
| **Protocol / port** | HTTP/1.1 on `8080` |
| **Metrics** | Prometheus `/metrics` on `9090` (`METRICS_PORT`), scraped by Alloy; the same registry is also pushed over OTLP/gRPC when an endpoint is set |
| **Health** | `GET /healthz` (liveness, `200 ok`, no dependency checks), `GET /readyz` (readiness: `200 ok` while the gRPC connections to product-catalog, currency and cart are READY, else `503 not ready: <names>`; 1.5 s limit), `GET /version` (JSON `service`, `version`, `commit`, `build_time`); `GET /_healthz` is the original liveness path and answers like `/healthz`. `frontend healthcheck` is the container probe |
| **State** | None server-side; session id lives in a browser cookie, carts live in `cart-service` |
| **Depends on (gRPC)** | `product-catalog-service`, `currency-service`, `cart-service`, `recommendation-service`, `checkout-service`, `shipping-service`, `ad-service`; optional: `review-service` (ratings and reviews, see below), `order-service` (order history and tracking, see "Orders"), `user-service` (accounts, see "Accounts") |
| **Called by** | Browsers / ingress / load generators |
| **Not used** | `payment-service` and `email-service` are only reached via `checkout-service`. `shopping-assistant-service` is **not** wired in |

## HTTP routes

All routes are prefixed with `BASE_URL` (empty by default).

| Route | Method | Description |
|---|---|---|
| `/` | GET, HEAD | Home and catalogue — hero and department tiles (landing only), search / sort toolbar, product grid (24 per page), pagination, currency picker, ad, cart size. Query parameters: `category` (department id), `q` (search text, 100 characters at most; invalid UTF-8 is dropped), `sort` (`name` default, `price_asc`, `price_desc`, `rating`), `page` (1-based). With `HX-Request` it returns only the `#catalog-results` fragment (plus a `<title>`); when the view would change the hero or heading (landing <-> search, category or page 2) it answers `HX-Redirect` instead |
| `/product/{id}` | GET, HEAD | Product page — product, gallery, price, stock, quantity select (1 to min(stock, 10)), recommendations, ad, rating summary, reviews and the review form. Unknown id: `404` page. `?rpage=N` selects the page of reviews; `?reviewed=1` shows the "review posted" message. With `HX-Request` and `rpage` it returns only the next `<li>` review items (htmx "load more") |
| `/product/{id}/reviews` | POST | Post a review (form fields `author_name`, `rating` 1-5, `comment`). Valid: `303` back to `/product/{id}?reviewed=1#reviews`. Invalid: the product page again with `422` and inline errors; review service not reachable: `503` with the form kept; reviews switched off or unknown product: `404`; `Sec-Fetch-Site: cross-site`: `403` |
| `/cart` | GET, HEAD | View cart — items, shipping estimate, total, recommendations. Lines whose product is no longer in the catalog (a cart outlives the catalog) are skipped, listed in a notice with an Empty cart button, logged once per request and not counted in the header. A line that holds more than is left shows "Only N left. You have Q in your cart ..." (or "Sold out") in red, a line that fits with 5 or fewer left shows "Only N left". The page is sent with `Cache-Control: no-store` (it holds the checkout form and its idempotency key, Back must not restore an old one) |
| `/cart` | POST | Add item (form fields `product_id`, `quantity` 1-10). `422` with a readable message when the product is out of stock or quantity plus what is already in the cart exceeds the stock; unknown product: `404`. The stock is the live stock of `inventory-service` when it answers (catalogue `stock` otherwise, see "Live stock"). With `INVENTORY_SERVICE_ADDR` set the order itself reserves the stock at checkout |
| `/cart/empty` | POST | Empty the cart |
| `/orders` | GET, HEAD | Order history of the signed-in user (`ListOrders` with `user_id`), or of the visitor's session when anonymous: confirmed orders only (`ListOrders` with `placed_only`), newest first, 10 per page (`?page=`, a page past the end shows the last page). Each row: short id, date, status badge, item count, thumbnails, total, link. Friendly empty state. Order service down: `503` page "Orders are not available right now"; `ORDER_SERVICE_ADDR` empty: `404` |
| `/orders/{id}` | GET, HEAD | Tracking page of one order of the user, or of the session when anonymous (`GetOrder` with the user or the session as guard): status badge, stage tracker, items, shipping address, tracking number, totals. An unknown, somebody else's or malformed id gives the same `404` page. With `HX-Request` it returns only the live part (badge, tracker, tracking number); `200` while the order is on its way, `286` once it is delivered or failed (htmx stops polling). With the mailbox on and a mail for the order, the page has a "View confirmation email" button (one `ListOrderEmails` call with a 1 s deadline, skipped for the htmx polls, silent on any failure) |
| `/emails` | GET, HEAD | The visitor's mailbox: ids of their orders (`ListOrders` with `user_id` when signed in, else with the session id; `placed_only`, first 50) go to ONE `ListOrderEmails`; rows (subject, recipient, link to the order, time, newest first) link to `/emails/{id}?order={order id}`. Friendly empty state "No emails yet". `Cache-Control: no-store`. Linked from the footer, `/orders` and `/account` (only while the mailbox is on). `EMAIL_SERVICE_ADDR` empty (or `ORDER_SERVICE_ADDR` empty): `404`; email-service down, slow or erroring: `503` page "Your emails are not available" on the mailbox routes only |
| `/emails/{id}?order={order_id}` | GET, HEAD | One mail. Ownership first: the order in `?order=` goes through `GetOrder` with the same user or session guard as `/orders/{id}`; only then `GetOrderEmail(email_id, order_id)`, and the answer must carry exactly that id and order. Not the visitor's order, unknown mail, a mail of another order, a missing or malformed `order`: the same `404` page and no body is fetched. Shows subject, recipient, time, the order link, the HTML body in `<iframe sandbox srcdoc="...">` (empty `sandbox`: no scripts, forms, popups or same-origin) and the plain text in a `<details>` below (open when the mail has no HTML part). `Cache-Control: no-store` on every answer |
| `/cart/checkout` | POST | Validate the form, call `checkout-service.PlaceOrder`, render the order page. The country is a dropdown (the names shipping-service accepts, United States first and preselected); the State field exists only for the United States: `static/js/checkout.js` hides and disables it for any other country, and the server ignores a state sent for another country, normalises `US`/`USA` to `United States` and requires a state for it. Signed in: the request carries `account_id` (the user id) and the cart key is the user id; anonymous: no `account_id`, the cart key is the session id; `user-service` unable to say who a present cookie belongs to: `503` instead of an order as a guest. The checkout form carries a hidden `idempotency_key` (22 random characters from `crypto/rand`, made when the cart page is rendered, not per submit; a malformed value is refused with `422`, a missing one is passed on empty) and goes to `PlaceOrder` as `idempotency_key`, so a double submit or a reload of the POST shows the same order page. Failures: `ABORTED` ("being processed", also a concurrent duplicate) gives the `409` page "Your order is being processed" with a link to Orders; `FAILED_PRECONDITION` starting with `out of stock:` gives a `422` page with checkout's message; every other failed order (declined card, `this attempt failed, start the checkout again` for a replay of a failed attempt, shipping rejected, form refused, `503`, `500`) is its own error page; all of them except `409` link back to the cart ("Back to your cart"), which renders a fresh form with a fresh key |
| `/ads/{id}/click?to={url}` | GET | Click counter of an ad: calls `ad-service.RecordClick(id)` best effort (1 s deadline, failures only logged at debug level, an unknown id or an old ad-service changes nothing for the visitor) and answers `302` with `Cache-Control: no-store`. `to` (the ad's `redirect_url`, URL-escaped) is followed ONLY when it is a local path: it starts with a single `/` (not `//`, not `/\`), is valid UTF-8, has no control characters, no scheme or host and is at most 2048 bytes; anything else, an empty or missing `to` included, goes to `/` (the click is still counted). Ad ids that are not 1 to 64 characters of `A-Za-z0-9._-` are not sent to the ad-service. Ad links on the pages point here; an ad without an `id` (ad-service from before click tracking) links straight to its target |
| `/setCurrency` | POST | Set the display currency cookie (`currency_code`) |
| `/register` | GET, HEAD, POST | Create an account (form fields `name`, `email`, `password`, optional hidden `next`). The form checks the service's limits first (name 1-100 characters, plain e-mail address, password 8-72 bytes) and shows each error next to its field with `422`; the password is never put back into the page. `user-service` answers: `ALREADY_EXISTS` is `422` "An account with this email already exists.", `INVALID_ARGUMENT` is `422` with its message, `RESOURCE_EXHAUSTED` is `429` with `Retry-After: 60`; a service that is down gives the `503` page "Accounts are not available". Success: sets `shop_auth`, claims the session's orders, merges the cart (see "Accounts"), then `303` to `next` (a safe local path), else to `/orders` if orders were claimed, else to `/account`. A signed-in visitor is sent to `/account`; `Sec-Fetch-Site: cross-site` posts get `403`; `USER_SERVICE_ADDR` empty: `404` |
| `/login` | GET, HEAD, POST | Sign in (fields `email`, `password`, optional hidden `next`; `?next=` on the GET is carried into the form). Wrong password, unknown e-mail and a malformed e-mail all give the same `422` "Wrong email or password." (no other hint); `429`, `503`, `403`, `404` and the success path as for `/register` |
| `/account` | GET, HEAD | The signed-in visitor's name and e-mail, a link to the orders (and "Your emails" while the mailbox is on) and a Sign out button. Anonymous: `303` to `/login?next=/account`. `user-service` down while a `shop_auth` cookie is present: `503`. `USER_SERVICE_ADDR` empty: `404` |
| `/logout` | POST | Sign out: `Logout` at user-service (best effort), expire `shop_auth`, `303` to `/`. `Sec-Fetch-Site: cross-site`: `403` |
| `/logout` | GET | Expire all cookies (including `shop_auth`, after a best-effort `Logout` call) and redirect to `/` |
| `/product-meta/{ids}` | GET | JSON of a single product. Kept for compatibility: no page or script uses it any more. Any error answers an empty `200` |
| `/static/*` | GET | `styles/*.css`, `js/htmx.min.js`, `js/theme-init.js` (blocking, in the head), `js/shell.js` (theme toggle and currency select), `js/gallery.js`, `js/checkout.js`, `js/faro-init.js` and `js/vendor/faro/*` (only referenced by pages while `FARO_COLLECTOR_URL` is set), `favicon.svg`, product images (`img/products/`). GET/HEAD only. Never sets a cookie. Every response has `Cache-Control` (`public, max-age=86400` for `img/` and `js/vendor/`, `public, max-age=300, must-revalidate` for the rest: nothing is fingerprinted, so nothing is `immutable`), `ETag` and `Last-Modified` (`304` on `If-None-Match` / `If-Modified-Since`) and `X-Content-Type-Options: nosniff`. Text types of 256 bytes or more (css, js, svg, json, html, txt, xml) are sent gzip-compressed to clients that accept it (`Vary: Accept-Encoding`, the compressed body is kept in memory, at most 64 files, and recomputed when size or mtime change; the ETag of the gzip variant ends in `-gzip`); images (webp) are never compressed. Brotli is not offered (would need a new dependency). Directories are `404` (no listing, no index) |
| `/favicon.ico` | GET | The logo (`static/favicon.svg`, `image/svg+xml`) with the `/static/` headers and no cookie |
| `/healthz` | GET | Liveness: `200 ok`, no dependency checked |
| `/readyz` | GET | Readiness: `200 ok` when the connections to product-catalog, currency and cart are READY, else `503` with `not ready: <backend names>` (error text of the connection is never shown). Waits at most 1.5 s, starts the connection if the channel is idle. The other backends are left out on purpose: a failure of recommendation, ad, shipping, checkout or an optional service degrades or fails single pages, and taking every pod out of the Service would turn that into a total outage |
| `/version` | GET | JSON `{"service","version","commit","build_time"}`; version from `SERVICE_VERSION`, ldflags or the embedded VCS data, `build_time` from ldflags `obs.BuildTime`, else the VCS commit time, else `unknown` |
| `/_healthz` | GET | Liveness (`ok`), kept for compose, the e2e tests and `tests/faro/run.sh`; same handler as `/healthz` |
| `/csp-report` | POST | Receiver of the browsers' Content-Security-Policy violation reports (`application/csp-report` or `application/reports+json`, at most 16 KiB, answers `204`; `400` for something that is not a report, `405` for other methods). Counted in `frontend_csp_reports_total{directive}`; a log line for at most 10 reports per 10 s. No session cookie, no user lookup, no policy header. See "Content-Security-Policy" |
| `/robots.txt` | GET | `Disallow: /` |

**Supported currencies** (whitelist in code, intersected with what `currency-service` offers): `USD`, `EUR`, `CAD`, `JPY`, `GBP`, `TRY`. Default is `USD`.

### Which backend each page calls

| Page | Calls |
|---|---|
| Home | currency (list + convert per product, both through the in-process cache, see "Performance"), product-catalog (`ListCategories` + `ListProductsFiltered`, 24 per page), inventory (ONE `GetStock` with the ids of the page, 1 s deadline, failures ignored), cart (get, then product-catalog `GetProduct` per cart line for the header count, through the 30 s product cache), ad (100 ms deadline, failures ignored), review (ONE `GetRatingSummary` with the ids of the page, 400 ms deadline, failures ignored) |
| Product | product-catalog (get), inventory (ONE `GetStock` for the product, 1 s deadline, failures ignored), currency, cart, recommendation → product-catalog (up to 4, through the product cache), ad, review (`ListReviews`, 5 per page, and ONE `GetRatingSummary` for the rating bars, 400 ms deadline, failures ignored) |
| Ad click | ad (`RecordClick`, 1 s deadline, failures ignored); nothing else |
| Post review | product-catalog (get, the product must exist), review (`AddReview`, 2 s deadline) |
| Cart | cart (get), shipping (quote with nil address), currency, product-catalog (`GetProduct` per line and per recommended id, parallel, through the product cache), inventory (ONE `GetStock` with the ids of the lines, 1 s deadline, failures ignored), recommendation |
| Checkout | checkout (PlaceOrder), then recommendation + currency for the confirmation page |
| Orders / order tracking | order (`ListOrders` / `GetOrder`, 1.5 s deadline) and, for the header navigation only, the cached catalog category list |
| Emails / email detail | order (`ListOrders` / `GetOrder`, 1.5 s deadline), then mailbox (`ListOrderEmails` / `GetOrderEmail`, 1.5 s deadline) and the cached catalog category list for the header navigation |
| Order tracking, extra | mailbox (ONE `ListOrderEmails` for the order, 1 s deadline, failures ignored) for the "View confirmation email" button |
| Register / sign in | user (`Register` / `Login`, 5 s deadline), then order (`ClaimOrders`, 1.5 s) and cart (`GetCart`, product-catalog `GetProduct` per line, inventory ONE `GetStock` for all lines, `AddItem`, `EmptyCart`) |
| Every request with a `shop_auth` cookie | user (`GetSession`, 1 s deadline, once per request; not for `/static`, `/favicon.ico`, `/healthz`, `/_healthz`, `/readyz`, `/version`, `/robots.txt`) |
| Account | nothing of its own: the identity comes from the request |

### RPC and latency budget per page

**RPCs, measured.** `TestRPCBudgetPerPage` (`cmd/server/budget_test.go`) serves each page through the real handlers against in-process fakes of every backend and counts every backend RPC (gRPC server interceptor; the review, inventory and currency fakes count at the client). Setup: cart of 3 lines, recommendation-service answers 5 ids (4 are used), display currency EUR, a full listing page of 24 cards (23 distinct prices), reviews and inventory on. "Cold" = every cache empty (first request after a start or after the TTLs), "warm" = the next request. The test fails when a page makes a different number of calls, so a new call has to change this table on purpose.

| Page | Cold | Warm | What is left when warm |
|---|---|---|---|
| Home (`/`) | 33 | 6 | cart, categories, listing, ads, stock, rating summaries (1 call each) |
| Product (`/product/{id}`) | 17 | 8 | product, cart, categories, recommendations, ads, stock, rating summary, review list (1 call each) |
| Cart (`/cart`) | 16 | 4 | cart, shipping quote, stock, recommendations (1 call each) |

The cold column is made of the supported-currency list (1) and the price conversions (home 23, product 1, cart 3), plus the product lookups: home 3 (cart lines), product 8 (the product itself, 3 cart lines, 4 recommended), cart 7 (3 lines, 4 recommended). The warm column has none of them except the product page's own `GetProduct`. Before the product cache every request made those product lookups: home 3, product 8, cart 7 calls, warm or not (cart page warm: 11 instead of 4). The catalog has no batch RPC and none was added (no proto change); the lookups run in parallel.

**Latency, computed not measured.** Every call has a deadline (see "Deadlines") and the stages of a page run one after another with the calls inside a stage in parallel, so the worst case (every call of a stage ending at its deadline) is the sum of the slowest call of each stage: home about 12 s (categories/currencies/cart 3 s, listing 3 s, prices 3 s, header cart count 3 s, ad 0.1 s), product about 12 s (first stage 3 s, second stage 6 s because the recommendations call the catalog after the recommender, header count 3 s, ad 0.1 s), cart about 13 s (first stage 3 s, cart lines 3 s, shipping quote and its conversion or recommendations 6 s, navigation 1 s). All of them are inside the server's 30 s `WriteTimeout`. These are upper bounds from the constants, not what a visitor sees: the real latency per route is `http_request_duration_seconds{route}` (the `frontend-overview` dashboard). **Not measured:** a latency distribution against the real backends (the compose stack was not run for this).

### Errors

Error pages never show stack traces or backend error text; those go to the server log only (the page footer shows the request id to find the log line). The backend's gRPC status code decides the page, the services pass their codes through:

| Backend status | HTTP | Page |
|---|---|---|
| `InvalidArgument`, `FailedPrecondition` | `422` | the backend's message (the `rpc error: code = ... desc =` wrapper and a `card_declined: ` style reason prefix are removed), e.g. the payment decline reason. `FailedPrecondition` starting with `out of stock:` (checkout's saga) is the page "Some items are out of stock" with checkout's message |
| `NotFound` | `404` | "Not found" (unknown product id, unknown order) |
| `Aborted` | `409` | "Your order is being processed" (checkout: the same order is already in flight; the backend text is not shown; links to Orders, not to the cart, because a fresh attempt while the first one runs could charge twice) |
| `Unavailable`, `DeadlineExceeded` | `503` | "Temporarily unavailable" |
| anything else | `500` | generic text, no details |

Our own input validation (add to cart, checkout form) answers `422` with the validation text, `400`/`403` use fixed texts. Error pages keep the header with the department nav and a page-specific `<title>`. htmx requests that fail get a small message for the `#page-alert` region (`HX-Retarget`, `HX-Push-Url: false`) and the page is left as it is; htmx is configured (`htmx-config` meta tag) to swap 4xx/5xx answers.
Until checkout-service passes the payment status through, a decline arrives as `Internal: failed to charge card: ... rpc error: code = InvalidArgument|FailedPrecondition desc = <reason>: <text>`; for that one message shape the frontend extracts `<text>` and shows it as `422`. Any other `Internal` stays a generic `500`.

### Deadlines

Every backend call has a deadline so that a hung service ends in a `503` page instead of a dropped connection (the server's `WriteTimeout` is 30 s): 3 s for catalog, currency, cart, recommendation and shipping (`backendTimeout` in `cmd/server/rpc.go`), 15 s for `PlaceOrder`, 100 ms for ads (1 s for the click counter, `adClickTimeout` in `cmd/server/ads.go`), 400 ms / 2 s for review-service reads / writes. They are constants, not configuration.

### Sessions & cookies

| Cookie | Purpose | Flags |
|---|---|---|
| `shop_session-id` | random UUID per visitor; used as the cart `user_id` | `HttpOnly`, **`Secure`**, `SameSite=Strict`, 48 h; set by pages only: never on `/static/*`, `/favicon.ico`, `/healthz`, `/_healthz`, `/readyz`, `/version`, `/robots.txt` |
| `shop_currency` | chosen display currency | `HttpOnly`, **`Secure`**, `SameSite=Strict`, 48 h |
| `shop_auth` | the sign-in token (opaque, from user-service); only there when signed in; never rendered into a page and never logged | `HttpOnly`, **`Secure`**, `SameSite=Strict`, `Path=/`, `Max-Age` = what is left of the token's life (14 days at user-service's default) |

> **Kubernetes gotcha — cookies are `Secure`.** Browsers only store `Secure` cookies over HTTPS (or `http://localhost`). If you reach the frontend over plain HTTP at a LoadBalancer/NodePort IP or hostname, the session cookie is dropped, every request becomes a new session, and the cart appears to be empty after "Add to cart". Use `kubectl port-forward` (→ `localhost`), or terminate TLS at the ingress/gateway, or set `ENABLE_SINGLE_SHARED_SESSION=true` as a demo workaround (see below).

## Configuration

| Variable | Required | Default | Description |
|---|---|---|---|
| `PRODUCT_CATALOG_SERVICE_ADDR` | **Yes** | — | `host:port` of product-catalog (gRPC), e.g. `product-catalog-service:3550` |
| `CURRENCY_SERVICE_ADDR` | **Yes** | — | e.g. `currency-service:7000` |
| `CART_SERVICE_ADDR` | **Yes** | — | e.g. `cart-service:7070` |
| `RECOMMENDATION_SERVICE_ADDR` | **Yes** | — | e.g. `recommendation-service:8080` |
| `CHECKOUT_SERVICE_ADDR` | **Yes** | — | e.g. `checkout-service:5050` |
| `SHIPPING_SERVICE_ADDR` | **Yes** | — | e.g. `shipping-service:50051` |
| `AD_SERVICE_ADDR` | **Yes** | — | e.g. `ad-service:9555` |
| `ORDER_SERVICE_ADDR` | No | `order-service:8085` | `host:port` of order-service (gRPC). Optional: lazy connection; while it is unreachable only `/orders` and `/orders/{id}` answer `503`. Set to an empty string to switch order history and tracking off (routes `404`, no Orders link, no "Track your order" button) |
| `USER_SERVICE_ADDR` | No | `user-service:8086` | `host:port` of user-service (gRPC). Optional: lazy connection; while it is unreachable the shop works as for an anonymous visitor and only `/login`, `/register` (posts), `/account`, `/orders`, `/orders/{id}` and checkout of a visitor who carries a `shop_auth` cookie answer `503`. Set to an empty string to switch accounts off (routes `404`, no Sign in link, a `shop_auth` cookie is ignored) |
| `INVENTORY_SERVICE_ADDR` | No | `inventory-service:8087` | `host:port` of inventory-service (gRPC). Optional: lazy connection; the pages overlay the live stock on the catalogue's `stock` (see "Live stock"). If it is unreachable, slow (1 s deadline) or does not know a product, the catalogue's stock is used and a warning is logged, never a `500`. Set to an empty string to switch live stock off (today's behaviour: the catalogue's stock) |
| `EMAIL_SERVICE_ADDR` | No | `email-service:8080` | `host:port` of email-service (gRPC, `hipstershop.mailbox.MailboxService`, same port as its `EmailService`). Optional: lazy connection; the mailbox pages (`/emails`, `/emails/{id}`) and the "View confirmation email" button depend on it. While it is unreachable only the two mailbox routes answer `503`. Set to an empty string to switch the mailbox off (routes `404`, no "Your emails" links, no button). The mailbox also needs `ORDER_SERVICE_ADDR` (order-service says whose mail is whose); with that empty the mailbox is off too |
| `REVIEW_SERVICE_ADDR` | No | `review-service:8084` | `host:port` of review-service (gRPC). Optional: if it is unreachable the pages render without stars and without reviews (see "Ratings and reviews"). Set to an empty string to switch ratings and reviews off completely |
| `PORT` | No | `8080` | HTTP listen port |
| `LISTEN_ADDR` | No | `` (all interfaces) | Bind address; leave empty in containers |
| `BASE_URL` | No | `` | URL path prefix when served under a sub-path (e.g. `/shop`); all routes and static URLs move under it |
| `BRAND_NAME` | No | `Everly` | Store name shown in the header, footer, page title and home hero (working name; the one place to rename the store) |
| `BRAND_TAGLINE` | No | `Everyday things, thoughtfully chosen.` | Tagline shown in the page title, the home hero headline and the footer |
| `FRONTEND_MESSAGE` | No | — | Optional announcement bar text shown above the header on every page |
| `ENABLE_SINGLE_SHARED_SESSION` | No | `false` | `true` makes every new visitor share one hard-coded session id (cart shared by everyone). Demo/test workaround only |
| `TEMPLATE_PATH` | No | `templates/*.html` | Glob of HTML templates (relative to `/app`) |
| `METRICS_PORT` | No | `9090` | Port of the Prometheus `/metrics` endpoint (scraped by Alloy). A value that is not a port falls back to `9090` with a warning |
| `PPROF_ADDR` | No | unset (no pprof) | `host:port` of a separate pprof listener, e.g. `127.0.0.1:6060`. Off unless set; never expose it. pprof is never served on the metrics port |
| `LOG_LEVEL` | No | `info` | `debug`, `info`, `warn` or `error`; anything else falls back to `info` with a warning |
| `SERVICE_VERSION` | No | build info, else `dev` | `service.version`, the `version` log field and the `build_info` label. Fallbacks in order: ldflags `-X <module>/internal/obs.Version=...` (and `.Commit=`, `.BuildTime=`), the VCS revision Go embeds in the binary (12 characters, `-dirty` if modified), `dev` |
| `HOSTNAME` | No | the OS hostname | `service.instance.id` of every signal (the pod name in Kubernetes, where the kubelet sets it); read by `internal/obs`, not something to set by hand |
| `DEPLOYMENT_ENVIRONMENT` | No | `local` | `deployment.environment` on every signal and the Pyroscope tag `environment` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | No | unset (telemetry off) | OTLP/**gRPC** endpoint for **traces, metrics and logs** (logs: see `OTEL_LOGS_EXPORTER`), e.g. `http://alloy:4317`. Telemetry is on only if this is a valid absolute http(s) URL; empty or malformed means off (one warning, never a crash). The legacy `COLLECTOR_SERVICE_ADDR` and `ENABLE_TRACING` are no longer read |
| `OTEL_LOGS_EXPORTER` | No | unset (`otlp`) | `none` (trimmed, any case): the logs are not pushed over OTLP, they are on stdout only; traces, metrics and profiles are not affected. In the cluster `none`, where a collector reads stdout. Unset or `otlp`: pushed; another value gives a warning and pushes |
| `OTEL_SDK_DISABLED` | No | unset | `true` (trimmed, case-insensitive) forces everything off: OTLP export and profiling, even if an endpoint or `PYROSCOPE_ADDR` is set |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | No | `grpc` | Documented knob; only gRPC is implemented, the value is not read |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | No | SDK default (`parentbased_always_on`) | Standard OpenTelemetry sampler variables, read by the SDK (tested for `always_on` and `always_off`) |
| `OTEL_RESOURCE_ATTRIBUTES` | No | unset | Extra resource attributes (`k=v,...`); applied after the defaults, so they can override them |
| `OTEL_SERVICE_NAME` | No | `frontend` | `service.name`; keep the default, dashboards depend on it |
| `OTEL_METRIC_EXPORT_INTERVAL` | No | `15000` | Milliseconds between metric pushes (also accepts durations such as `15s`) |
| `PYROSCOPE_ADDR` | No | unset (profiling off) | Pyroscope URL (SDK push protocol, not OTLP). The only switch: no default address, `ENABLE_PROFILING=1` alone starts nothing |
| `ENABLE_PROFILING` | No | unset | `0` forces profiling off even with `PYROSCOPE_ADDR`; any other value changes nothing |
| `FARO_COLLECTOR_URL` | No | empty (Faro off) | Grafana Faro receiver URL **as the visitor's browser reaches it**, e.g. `https://faro.example.com/collect` (Alloy `faro.receiver`). Only `http://` or `https://`, a host, no credentials; anything else stops the process at start with a message. Empty: no Faro script, config block or `traceparent` meta tag is rendered. See the README section "RUM (Grafana Faro)" |
| `FARO_APP_NAME` | No | `everly-frontend` | Faro `app.name` (at most 128 characters) |
| `FARO_APP_VERSION` | No | `SERVICE_VERSION`, else build info, else `dev` | Faro `app.version` (the same version the server reports) |
| `FARO_ENV` | No | `local` | Faro `app.environment` |
| `CSP_MODE` | No | `report-only` | Content-Security-Policy: `report-only` (header `Content-Security-Policy-Report-Only`, nothing is blocked), `enforce` (blocking) or `off` (no header). Any other value stops the process at start. See "Content-Security-Policy" |
| `FARO_SESSION_SAMPLE_RATE` | No | `1` | Share of browser sessions that report, a number from 0 to 1 (checked at start) |

Notes:

- All seven `*_ADDR` variables marked **Yes** in the table are **mandatory** (the others, e.g. `REVIEW_SERVICE_ADDR`, `INVENTORY_SERVICE_ADDR` and `EMAIL_SERVICE_ADDR`, are optional): a missing one stops the process at startup with one JSON error line (`invalid configuration`) and exit code 1. They are plain `host:port` (no scheme). Use FQDNs (`svc.<namespace>.svc.cluster.local:<port>`) if services live in other namespaces.
- gRPC connections use `grpc.NewClient` (lazy): the pod starts and `/healthz` returns `ok` even if every backend is down (`/readyz` answers `503` while the catalogue, currency or cart service is unreachable). Page loads then fail with a 503 or 500 error page until backends return (each backend call times out after at most 3 s, see "Deadlines").
- The earlier README listed `ENV_PLATFORM`; it is **not read by the code**.
- Log level comes from `LOG_LEVEL` (default `info`). It used to be hard-coded to `debug`: the per-request `request started` line and the handlers' debug lines are now only visible with `LOG_LEVEL=debug`; the per-request access line `request complete` stays at `info`.
- Traces, metrics and logs share one OTLP/gRPC endpoint (Alloy); profiles go to Pyroscope (via Alloy). Metrics are also scraped from `/metrics` on `METRICS_PORT`. `service.instance.id` is the pod hostname, so replicas stay distinct in Mimir.
- `/metrics` is served on `METRICS_PORT` (default `9090`, was `9464`; the metric names did not change). The same registry is bridged into OTLP, so a scrape and a push carry the same names; the local Alloy scrapes `:9090`.
- Logs: the `logrus` logger writes the shared JSON shape to stdout and mirrors every record over OTLP; see Observability for the fields.

## Look and feel

- **Brand:** one configuration point, `BRAND_NAME` / `BRAND_TAGLINE` (read once at startup in `cmd/server/brand.go`, passed to every template as `brand_name` / `brand_tagline`). The logo is an inline SVG mark (`templates/icons.html`, `static/favicon.svg`); no image files, fonts or CDNs are loaded from anywhere else.
- **Design system:** `static/styles/styles.css` defines CSS custom properties for colour, type scale, spacing, radius and shadows, then layout and components; `cart.css` and `order.css` hold page-specific rules. System font stacks only: one system-ui sans for everything (`--font-display` for headings and the wordmark: weight 700, letter-spacing -0.02em; `--font-sans` for body; `--font-mono` for ids), no web fonts.
- **Palette ("Evergreen & Oat"):** one theme in two modes. Light: oat page `#f4f3ee`, white cards, text `#17211b`, evergreen accent `#1f5a43` (logo, primary buttons, links, focus), soft green `#dfeadf` (hero, badges), brass `#a58334` for stars and small highlights (`--color-brass`). Dark: `#0f1512` page, `#171f1b` cards, accent `#7fcf9f`, brass `#d4b25e`. Success is a teal-blue (`#0a6578` / `#66d0d8`) so it does not read as the brand accent; danger stays red. Everything is a token in `styles.css`: the `:root` block (light), the `prefers-color-scheme: dark` block and the `:root[data-theme="dark"]` block (keep the two dark blocks identical; the checker fails when they differ). The logo in `templates/icons.html` paints with the accent tokens; `static/favicon.svg` carries the same two colours as literals (a favicon cannot read the page tokens, and it follows the OS setting, not the header toggle). Star glyphs are CSS masks painted with `--color-star` / `--color-star-empty`. The only literal colour left in the stylesheets is the white page behind the mail iframe (the mail brings its own page).
- **Light / dark:** follows `prefers-color-scheme`; the header toggle stores an explicit choice in `localStorage` (`theme`), applied by a small inline script in `<head>` before the stylesheets so there is no flash of the wrong theme. Without JavaScript or storage the toggle is hidden or not remembered and the OS setting applies.
- **Responsive / accessible:** product grid 2 / 3 / 4 columns (phone / tablet / desktop), square photo frames (`aspect-ratio` + `object-fit`) so square webp and older non-square jpgs both fit; skip link, landmarks, visible focus rings, `prefers-reduced-motion` respected.
- **Catalogue UI:** `templates/catalog.html` holds the department nav (`nav_extra`, also on cart, order and error pages), department tiles, the search/sort toolbar (`catalog_toolbar`), the results area (`catalog_results`, the htmx fragment) and `catalog_pagination`; styles in `static/styles/browse.css`. Every control is a plain link or GET form; with htmx (`static/js/htmx.min.js`, version 2.0.11, vendored, sha256 `d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717`; the audit of 2026-10-27 found it byte-identical to `https://unpkg.com/htmx.org@2.0.11/dist/htmx.min.js`) the toolbar and the pager replace `#catalog-results` (`hx-swap="outerHTML"`) and push the URL.
- **Page titles:** `<page> | brand` (product name, department, "Search results", "Cart", "Order complete", the error title); the landing page keeps `brand | tagline`.
- **Form controls:** the border of inputs, selects and secondary buttons (`--color-control-border`) has at least 3:1 contrast against page, surface and surface-2 in light and dark (computed in `cmd/server/css_test.go` and in `tools/check-contrast.py`).
- **Contrast check:** `python3 tools/check-contrast.py` (stdlib only, no install) reads the tokens from `static/styles/styles.css` and prints the WCAG ratio of every pair that matters in both themes (text and muted text on page and cards, links, button label on accent, text on soft backgrounds, danger and success text, control border and focus ring and logo >= 3:1, brass >= 3:1 as a graphic, success hue away from the accent); it exits 1 when one fails or the two dark blocks differ. Run it after any colour change.
- **Checked so far:** templates rendered with sample data by a throwaway preview server and screenshotted with headless Chromium (Playwright) at 360, 390, 430, 768 and 1280 px, light and dark, with no horizontal overflow; the theme toggle and reload persistence were checked the same way. Not yet checked against the running stack, and that screenshot run predates the Evergreen & Oat theme (not re-taken here: the integrator does that). Contrast ratios of the current palette are computed by `tools/check-contrast.py` (all pairs pass in both themes when it was last run); no axe/Lighthouse run.

## Orders

Order history and tracking come from `order-service` (proto copied to `proto/orders/orders.proto`, stubs in `genproto/orders/`: its own Go package `frontend/genproto/orders`, because `Money`, `Address` and `OrderItem` clash with `demo.proto`; only the `go_package` option differs from the service's file. Regenerate: `protoc -I proto/orders --go_out=genproto/orders --go_opt=paths=source_relative --go-grpc_out=genproto/orders --go-grpc_opt=paths=source_relative proto/orders/orders.proto`, protoc 3.21.12, protoc-gen-go 1.36.11, protoc-gen-go-grpc 1.6.1). The frontend only reads orders; creating and confirming them is checkout's job.

- **Whose orders:** a signed-in visitor's orders are asked for by `user_id` and the tracking page passes the user as the `GetOrder` guard (and refuses an order whose `user_id` differs); an anonymous visitor's by the session cookie (`shop_session-id`) as below (see "Accounts"). The history asks for the session's orders; the tracking page passes the session as the `GetOrder` guard and additionally refuses an order whose `session_id` differs. Unknown, foreign and malformed ids (checked against the service's id rule before any call) all give the same `404` page.
- **Tracker:** an ordered list Placed, Processing, Shipped, Delivered. Each stage says its state in words (Done, Current step, Pending, `aria-current="step"` on the current one), not by colour only; reached stages show their time, pending ones "Expected <time>, in about N minutes". A stage counts as reached when `status` is at or past it or its timestamp is not after `evaluated_at`; the "in about" text and the "Status as of" line use `evaluated_at`, never the browser clock. Times are shown in UTC. PENDING shows "We are still processing your payment" (no tracker, no tracking number); FAILED shows the failure reason (HTML-escaped like every value). The history only lists confirmed orders (`placed_only`).
- **Live refresh:** while the order is not DELIVERED or FAILED the live part is wrapped with `hx-get` on the same URL and `hx-trigger="every 15s"` (`hx-swap="innerHTML"`); the answer is `286` once it is delivered or failed, which stops htmx. Without JavaScript the page says to reload. If a poll finds the service unavailable the page is left as it is (`204`) and the next poll tries again. Screen readers are not told about the changes (no live region: replacing the whole region every 15 s would re-read it).
- **Pictures:** an order line's picture is only used if it is a path under `/static/img/products/` (no `..`, no query), otherwise the line has an empty picture box.
- **Degradation:** like `REVIEW_SERVICE_ADDR`: lazy connection, 1.5 s deadline. Any failure of the call other than NotFound (down, slow, an error from the service) gives the `503` page "Orders are not available right now" on `/orders` and `/orders/{id}` only, with no backend text; nothing else in the shop calls the service. The header shows an Orders link (next to the cart) and the confirmation page a "Track your order" button linking to `/orders/<order id>` only when the feature is on.
- **Checked:** `GOTOOLCHAIN=auto go vet ./... && go test -race -count=1 ./...` and golangci-lint v2.11.4 (fake order client: history empty, paging, session isolation, badges; tracking per status, stages from `evaluated_at`, FAILED reason and names escaped, foreign and unknown `404` without leaks, service down or hung `503`, fragment shape, polling attributes, feature off). By hand with headless Chromium against the frontend binary on the host and a Go stub of all backends (stub orders advance with the wall clock): history, tracking in every state, light and dark, 1440 and 390 px, no horizontal overflow; the page refreshed itself without a reload from "Order placed" to "Delivered" and polling stopped (`286`); the confirmation page's "Track your order" link opened the new order's tracking page.
- **Not run:** against the real order-service, or with checkout creating real orders in it (checkout has to store them there first: the order id on the confirmation page must be the order-service id, and `session_id` the frontend's session id); `-tags e2e` tests (only vetted); the compose stack; Firefox/WebKit; a screen reader.

## Accounts

Sign-in comes from `user-service` (proto copied to `proto/users/users.proto`, stubs in `genproto/users/`, Go package `frontend/genproto/users`; only the `go_package` option differs from the service's file; regenerated with `protoc -I proto/users --go_out=genproto/users --go_opt=paths=source_relative --go-grpc_out=genproto/users --go-grpc_opt=paths=source_relative proto/users/users.proto`, protoc 3.21.12, protoc-gen-go 1.36.11, protoc-gen-go-grpc 1.6.1). `proto/orders/orders.proto` gained `ClaimOrders` and `proto/demo.proto` gained `PlaceOrderRequest.account_id = 7` (additive; `demo.pb.go` was regenerated with the protoc-gen-go 1.34.2 that made the old file, so its diff is only the new field).

- **Identity:** `cmd/server/accounts.go`. The middleware `withUser` (inside the logging middleware) reads `shop_auth` and calls `GetSession` once per request with a 1 s deadline; the user (id, e-mail, name; never the token) goes into the request context and the template data (`user`). No cookie: no call, anonymous. A cookie that cannot be a token, or one the service answers `UNAUTHENTICATED`/`NOT_FOUND` for (stale, expired, logged out elsewhere), is expired and the request goes on as anonymous. A service that cannot answer (down, slow): anonymous for that request, the cookie is KEPT (an outage must not sign everybody out), and the pages that cannot be right without the identity (`/account`, `/orders`, `/orders/{id}`, checkout) answer `503` instead of showing a guest's view.
- **Cart key:** signed in = the user's id, anonymous = the `shop_session-id` cookie. Cart, recommendations and `PlaceOrderRequest.user_id` use that key; `PlaceOrderRequest.account_id` is the user id (empty when anonymous). Checkout therefore stores the order with `session_id` = `user_id` = the user id.
- **After a successful sign-in or registration** (`finishSignIn`): set `shop_auth`, `ClaimOrders(session_id = the shop_session-id cookie, user_id)`, merge the cart, redirect. The merge reads the anonymous cart, adds each product (lines of one product summed) to the user's cart capped by stock like add-to-cart (what the user's cart already holds counts; out-of-stock and no-longer-listed products are skipped), then empties the anonymous cart. It is not atomic (cart-service has no such call): when a call fails half way the anonymous cart is left alone, so nothing is lost, and what was already added is capped by the stock again at the next sign-in. Failures of the claim and the merge are logged and never fail the sign-in. With `ENABLE_SINGLE_SHARED_SESSION=true` neither is done (everybody's "anonymous" orders and cart share one id there, no user may take them).
- **`next`:** only a local path is followed: it must start with a single `/`, not `//` or `/\`, contain no backslash and no control character (browsers drop tabs and newlines inside a URL, so `/<TAB>/evil.com` would become `//evil.com`) and parse without scheme or host; anything else is dropped (`/account` or `/orders` is used instead). It is used as written (it includes `BASE_URL` when it should). A signed-out visitor who opens `/account` is sent to `/login?next=/account`.
- **Forms:** the same look as the review form (`.field`, `.input`, `.field-error`, `.form-notice`), in `templates/account.html` and `static/styles/accounts.css`; light and dark follow the design tokens; wide layout (form card next to a short explanation from 900 px). Every control has a `<label>`, errors are inline with `aria-invalid` and `aria-describedby` and summarised in a `role="alert"` box with links to the fields; `autocomplete` is set (`username`/`current-password`, `email`/`new-password`/`name`); the pages are `Cache-Control: no-store`. The forms carry `novalidate` so that the server's messages are the ones shown. CSRF: no token, like the other forms: `SameSite=Strict` cookies and `Sec-Fetch-Site: cross-site` posts are refused with `403` (this also stops a site from signing a visitor in to the attacker's account).
- **Header and footer:** a "Sign in" link (always with its text) or the name (text from 720 px, an icon below) linking to `/account`, next to the Orders link; footer link too. Nothing is shown when accounts are off.
- **Degradation:** like reviews and orders (lazy connection); see the `USER_SERVICE_ADDR` row and the identity paragraph above. `GET /logout` (wipe the anonymous cookies) also calls `Logout` best effort and expires `shop_auth`.
- **Not in this demo:** password reset, e-mail verification, "remember me" choices, changing the name or password.
- **Local compose:** `local/compose.yaml` wires `USER_SERVICE_ADDR=user-service:8086`. Without a reachable user-service the shop works and the account pages answer `503` (or set `USER_SERVICE_ADDR=` to hide them).
- **Checked:** `GOTOOLCHAIN=auto go vet ./... && go test -race -count=1 ./...`, `gofmt -l`, golangci-lint v2.11.4, `go vet -tags e2e ./...`, all against fakes (in-memory user client, fake order client, per-user fake cart): register and login set the cookie with the flags, wrong password / unknown e-mail / malformed e-mail give the same `422` page, duplicate e-mail `422`, rate limit `429` + `Retry-After`, inline validation, logout (POST and GET) expires the cookie and calls `Logout`, invalid and stale cookies are anonymous, `GetSession` once per request and never without a cookie, claim called with (session id, user id), cart merge with stock caps and failure cases, `account_id` in checkout only when signed in, orders by user or session, `GetOrder` guard, unsafe `next` values (`//evil.com`, `/\evil.com`, `https://evil.com`, control characters), accounts off, service down, no token or password in any page, redirect or log line.
- **Not run:** against the real user-service, the real order-service `ClaimOrders` or checkout with `account_id`; the compose stack; a browser (no screenshots yet, the integrator takes them); `-tags e2e` tests (only vetted); a screen reader.

## Live stock

Stock comes from `inventory-service` (proto copied verbatim to `proto/inventory/inventory.proto`, stubs in `genproto/inventory/`, Go package `frontend/genproto/inventory`; only the `go_package` option differs from the service's file; generated with `protoc -I proto/inventory --go_out=genproto/inventory --go_opt=paths=source_relative --go-grpc_out=genproto/inventory --go-grpc_opt=paths=source_relative proto/inventory/inventory.proto`, protoc 3.21.12, protoc-gen-go 1.36.11, protoc-gen-go-grpc 1.6.1). `proto/demo.proto` gained `PlaceOrderRequest.idempotency_key = 8` (additive; `demo.pb.go` regenerated with protoc-gen-go 1.34.2, the diff is the new field plus the descriptor bytes).

- **One helper:** `overlayStock` (`cmd/server/inventory.go`) asks `GetStock` ONCE per page with the distinct ids of the products the page shows (at most 100, the service's limit) and a 1 s deadline. Used by the home grid (also the htmx fragment, search and paging), the product page, the cart, add to cart and the cart merge at sign-in.
- **Fallback:** the catalogue's `stock` is used for every product when the service is switched off (`INVENTORY_SERVICE_ADDR=`), unreachable, slow, answers an error, or leaves a product out of its answer (unknown to it). A failed call is logged at warn ("live stock unavailable"); the page never fails because of it.
- **Badges:** 0 or less left: "Out of stock" (the add-to-cart button is disabled on the product page); 1 to 5: "Only N left"; more: no badge ("In stock" on the product page). The quantity select on the product page goes to min(live stock, 10).
- **Limits:** add to cart refuses (`422`, readable message) a product with nothing left and a quantity that, together with what the cart already holds, is more than the live stock ("Only 4 of Pan in stock, and 3 already in your cart."). The cart page marks a line that holds more than is left or is sold out and a line that fits with 5 or fewer left ("Only N left"). The Place order button stays enabled: checkout is the one that decides.
- **Cart merge at sign-in:** the anonymous lines are capped by the live stock minus what the user's cart already holds, with ONE `GetStock` for all lines (the catalogue's stock when the service does not answer).
- **Idempotency key:** the cart page renders a hidden `idempotency_key` (16 bytes from `crypto/rand`, 22 URL-safe characters) in the checkout form. It is made when the form is rendered, not per submit, so a double click or a reload of the POST sends the same key and checkout answers with the same order. A failed attempt's key is spent (checkout answers `this attempt failed, start the checkout again`), so every checkout error page links back to the cart, and the cart page is `no-store` so Back does not restore the old form.
- **Local compose:** `local/compose.yaml` wires `INVENTORY_SERVICE_ADDR=inventory-service:8087`. If the service is unreachable the catalogue's stock is used (a page can wait up to 1 s for the failed call; or set `INVENTORY_SERVICE_ADDR=` to skip it).
- **Checked:** `GOTOOLCHAIN=auto go vet ./...`, `go vet -tags e2e ./...`, `gofmt -l .`, `go test -race -count=1 ./...`, golangci-lint (the repo's `.golangci.yaml`), all against a fake in-memory inventory client and fake checkout (overlay on grid, fragment, product, cart and merge; one call per page; thresholds; fallback when off, down, hung or id missing; limits; note texts; key present, 22+ characters, fresh per render, passed through, double submit shows the same order; `409`, out-of-stock, spent-attempt and declined pages with their links; `no-store`). Not run: against the real inventory-service and checkout-service, the container image of this version, screenshots, the e2e suite (`tests/e2e`, needs a running shop).

## Mailbox

The confirmation mails the shop "sent" (nothing leaves the demo) are kept by `email-service` and shown here. The proto is copied verbatim from the slice-6 contract to `proto/mailbox/mailbox.proto` (package `hipstershop.mailbox`; only the `go_package` option `frontend/genproto/mailbox;mailbox` is added), stubs in `genproto/mailbox/`, generated with `protoc -I proto/mailbox --go_out=genproto/mailbox --go_opt=paths=source_relative --go-grpc_out=genproto/mailbox --go-grpc_opt=paths=source_relative proto/mailbox/mailbox.proto` (protoc 3.21.12, protoc-gen-go 1.36.11, protoc-gen-go-grpc 1.6.1). Code: `cmd/server/mailbox.go`; templates `templates/mailbox.html`; styles `static/styles/mailbox.css` (design tokens, so light, dark and the wide layout follow; one column on phones, card with button from 720 px).

- **The frontend is the guard.** email-service does no access control, it is handed order ids. A list only asks for order ids that order-service returned for the visitor (user id when signed in, else session id) and drops any mail in the answer whose order was not asked for. A detail page first runs `GetOrder` with the same guard as `/orders/{id}` (shared helper `ownedOrder`), and only then `GetOrderEmail`; the mail must come back with the asked id and order, else `404`. A foreign, unknown or malformed pair gives the same `404` page and the body is never fetched.
- **The HTML body is untrusted.** It is shown in `<iframe sandbox srcdoc="...">`: `sandbox` with no value and no `allow-*` token (no scripts, forms, popups, top navigation or same-origin), `referrerpolicy="no-referrer"`. The body is passed to the template as a plain `string`, never as `template.HTML`: `html/template` treats `srcdoc` as an HTML-typed attribute and attribute-escapes a string there (`"`, `<`, `>`, `&`, `'`), the browser decodes the value once and reads the mail as the iframe's document, so a body with `"`, `<script>` or `&quot;` stays inert. The plain text version sits below in a `<details>` (open when there is no HTML part), escaped like any text. Subject and recipient are escaped text too.
- **No inline script** on the mailbox pages (they add none; the shared header and footer keep their existing theme script). The iframe has a fixed height (70 vh, at least 420 px) because auto-sizing would need script.
- **`Cache-Control: no-store`** on `/emails` and `/emails/{id}`, also on their 404 and 503 answers (personal mail must not sit in a shared or back/forward cache).
- **Order page:** "View confirmation email" (newest mail of the order) from ONE `ListOrderEmails` call with a 1 s deadline; not made for the htmx status polls; any failure is logged at warn and the button is simply left out.
- **Links** "Your emails" in the footer, on `/orders` and on `/account`, only when the mailbox is on.

| Situation | `/emails`, `/emails/{id}` | Order page | Links |
|---|---|---|---|
| `EMAIL_SERVICE_ADDR` empty, or `ORDER_SERVICE_ADDR` empty | `404` | no button | hidden |
| email-service down, slow (1.5 s) or erroring | `503` "Your emails are not available" (no backend text) | `200`, no button (waits at most 1 s) | shown |
| order-service down | `503` "Orders are not available" | as before | shown |
| user-service cannot resolve a `shop_auth` cookie | `503` "Accounts are not available" | as before | shown |
| visitor has no orders / no mail yet | `200`, "No emails yet" | no button | shown |
| not the visitor's order or mail, or a malformed id | `404`, no body fetched | | |

- **Local compose:** the integrator wires `EMAIL_SERVICE_ADDR` (default `email-service:8080`, which is where the compose service lives) and the email-service side of the proto. Until email-service answers `MailboxService`, the mailbox pages answer `503` (`Unimplemented` counts as down) and the order page has no button.
- **Checked:** `GOTOOLCHAIN=auto go vet ./...`, `go vet -tags e2e ./...`, `gofmt -l .`, `go test -race -count=1 ./...`, golangci-lint (the repo's `.golangci.yaml`), against a fake mailbox client, fake order client and fake user client: list by session and by user (the exact `ListOrders` request, only owned ids sent on, foreign mails dropped), empty states, detail with the guard (another visitor, another user, an email of another order, a service that hands out a foreign mail, malformed or missing `order`: `404` and `GetOrderEmail` not called), iframe attributes and escaping (a body with `"`, `<script>`, `&quot;` and `</iframe>` decodes back to itself from one attribute value and nothing is live around it), no inline script in `<main>`, `no-store` on every answer, off and down (`404`, `503` without backend text, hung service ends quickly, other pages unaffected), links shown and hidden, the order-page button present, absent, newest mail, silent on error, 1 s deadline, no call for polls, CSS tokens and mobile rules present.
- **Not run:** against the real email-service (no real `MailboxService` yet), the compose stack, a browser (no screenshots, a real sandboxed iframe was not rendered, the integrator takes them), the e2e suite (`tests/e2e`, only vetted), a screen reader, the container image of this version.

## Ratings and reviews

Stars and reviews come from `review-service` (proto copied to `proto/reviews.proto`, stubs in `genproto/reviews*.pb.go`; only the `go_package` option differs from the service's own file). The catalogue's own `rating` / `review_count` fields are no longer shown.

- **Grid** (home, department, search, paging and the htmx fragment): each card with reviews shows stars and the count; one `GetRatingSummary` call per page, not one per product. Products without reviews show nothing.
- **Product page:** the rating under the title (links to `#reviews`), then the average, the review count, the reviews newest first (5 per page) and the "Write a review" form. Next to the average, five rating bars (below). Paging: plain "Older reviews" / "Newer reviews" links (`?rpage=N`); with htmx, "Show more reviews" appends the next page in place.
- **Rating bars (product page):** five rows from `RatingSummary.star_counts`, 5 stars on top: label, a bar whose width is the share of all reviews (count / total, one decimal) and the number of reviews at the right. The bars come from ONE extra `GetRatingSummary` call for the product (in parallel with `ListReviews`, same 400 ms deadline; the "load more" fragment makes none). Each row has a text alternative ("3 reviews rated 5 stars", "1 review rated 1 star"); the drawn parts are `aria-hidden` and the count is printed, so nothing depends on colour or length alone. Bars are left out when there are no reviews, when `star_counts` is missing (older review-service), does not have exactly 5 non-negative entries, does not add up to the review count, or does not match the count `ListReviews` just returned (a review arrived between the two calls) and when the summary call fails; the rest of the section is unchanged. Grid cards do not show bars. Styles in `static/styles/reviews.css` (theme tokens, so light, dark and the wide layout follow; `forced-colors` fallback).
- **Form:** name (1-80 characters), rating (radio buttons drawn as stars, arrow keys work), review text (1-2000 characters). The same limits as review-service are checked here first; errors are shown above the form and next to each field, the entered values are kept, and the post redirects back on success (post/redirect/get). Review text is always HTML-escaped (`html/template`); line breaks are kept by CSS.
- **Accessibility:** a rating reads "4.5 out of 5, 12 reviews" (the stars themselves are `aria-hidden`), form fields have labels, radio stars are real focusable inputs with a focus ring, colours come from the theme tokens (`--color-star` in `static/styles/reviews.css`) in light and dark.
- **CSRF:** like the other forms there is no token. Visitor state is in `SameSite=Strict` cookies and a review carries no identity; additionally a post with `Sec-Fetch-Site: cross-site` is refused.
- **Degradation:** the connection is lazy and `REVIEW_SERVICE_ADDR` defaults to `review-service:8084`, so a missing or down service never stops the pod or the pages: grid cards have no stars, the product page shows "Reviews are not available right now" (the form is still there and answers `503` if the service stays down), and reads are cut off after 400 ms. With `REVIEW_SERVICE_ADDR=` (empty) the reviews block and the stars are not rendered at all.
- **Checked:** `GOTOOLCHAIN=auto go vet ./... && go test -race ./...` (fake review client: one batched call, stars, service down or hung, switched off, validation, XSS, paging, fragment, post/redirect). By hand with headless Chromium against the real review-service image (seeded) and the frontend binary on the host with stub catalog/currency/cart backends: grid stars at 1280 px, product page with reviews, load more with htmx and with JavaScript off, invalid and valid post, arrow-key rating, light and dark, 390 px without horizontal scroll, review service stopped (200 without stars, post gives 503), `REVIEW_SERVICE_ADDR` unset (service not resolvable: 200, first request ~350 ms) and empty. Not run: the container image of this version, screen readers, contrast measured with a tool.
- **Not changed:** the "Top rated" sort still uses the catalogue's `rating` field, not review-service.

## Ads and recommendations

Ads come from `ad-service` (`proto/demo.proto` gained `Ad.id = 3` and the `RecordClick` / `GetAdStats` rpcs and messages, copied from the slice-7 contract; `GetAdStats` is not called by the frontend). `demo.pb.go` and `demo_grpc.pb.go` were regenerated with protoc-gen-go 1.34.2 / protoc-gen-go-grpc 1.5.1 built from the module cache (regenerating the old proto first gave the committed files byte for byte), `reviews*.pb.go` with 1.36.11 / 1.6.1.

- **`context_keys` of `GetAds`:** home page without parameters: none (the ad-service picks any ad); department page (`?category=`): the department id; search page (`?q=`): the search words, lower-cased, split on whitespace, at most 5; both together: the department id, then the words; product page: the product's categories, as before. The htmx results fragment loads no ad (unchanged).
- **Links:** `/ads/{id}/click?to=<url-escaped redirect_url>` (route table above). Ads off, no ad, or ad-service down or slow (100 ms): no ad slot, the page is unchanged.
- **Recommendations:** the product page passes the viewed product id, the cart page the ids of the cart lines that still exist in the catalogue (checked, no change needed); the order confirmation page passes none. Which products come back is recommendation-service's business.
- **Checked:** `GOTOOLCHAIN=auto go test -race -count=1 ./...` with fake ad, review and recommendation servers: bar arithmetic, rounding and markup, no bars without or with inconsistent `star_counts`, summary failure, context keys per page type, click link markup, 302 for local paths, open-redirect attempts (`//evil.com`, `/\evil.com`, `https://evil.com`, `javascript:`, tabs, newlines, NUL, DEL, C1 controls, invalid UTF-8, empty, missing, too long), `RecordClick` errors and a hung ad-service (delay bounded by the deadline), what the product and cart pages pass to `ListRecommendations`. Not run: against the real ad-service, review-service or recommendation-service, in a browser (screenshots are taken by the integrator), screen readers.

## Product images

The photos in `static/img/products/` (webp, 1000 px and 600 px thumbnails) come from DummyJSON (`https://cdn.dummyjson.com/product-images/...`, dataset retrieved 2026-10-27). DummyJSON itself is MIT licensed; the licence and provenance of the **images** on its CDN could not be found, so **the licence status of the product photos is UNVERIFIED** (assumed MIT, not confirmed). Brand and product names are the dataset's and are used as demo data only. Details and the selection are in `apps/product-catalog-service/data/seed/SOURCES.md` of the platform-demo repository. Do not publish this store outside a demo before the image licence is clarified. The attribution notice is in [`NOTICE`](NOTICE) (it says "licence not verified" and does not claim a licence for the images); the source code is Apache-2.0 (`LICENSE`).

## Performance: static caching and the currency cache

**Static files** (`/static/*`, `/favicon.ico`, `cmd/server/static.go`): see the `/static/*` row in "HTTP routes" (Cache-Control, ETag/Last-Modified/304, gzip for text types, no directory listing, never a `Set-Cookie`). Not done: brotli (no encoder in the standard library, so it would be a new dependency), compression of the dynamic HTML pages (left to the ingress/CDN), fingerprinted URLs (`?v=<hash>`, which would allow `immutable`), the order-line images (the order stores the full picture path at checkout; only the cart uses the thumbnail).

**Currency cache** (`cmd/server/currency_cache.go`, in-process, per replica, no env switches):

- `GetSupportedCurrencies` (after the whitelist): 5 minutes. `Convert`: 60 seconds, keyed by (from currency, units, nanos, to currency). Concurrent identical lookups share one RPC (singleflight, written here: `golang.org/x/sync` is not a dependency). Errors are never cached. The convert map is bounded at 4096 entries (stale entries go first, a map full of live ones is cleared). Results are copies, so a handler can not change the cache.
- Why the service's answers are cached instead of a rate: currency-service converts through EUR in floating point and floors units and nanos separately, and its API exposes no rate. Computing locally from a derived rate could not reproduce its output exactly; caching its answers does (byte-identical `Money`, the rounding in `money/` and `renderMoney` is untouched). A same-currency conversion (`avoidNoopCurrencyConversionRPC = true`) is answered locally and exactly, without the service and without the cache: the service's own answer for USD to USD is not always the input (a node run of a copy of the algorithm of `currency.ts` over 1196 USD amounts: 596 came back one nano low, e.g. 29.99 USD as 29.989999999). See "Money display".
- The fetch runs on a context that outlives the caller that started it (bounded by `backendTimeout`), so one visitor leaving does not fail the others waiting for the same answer; each caller still stops waiting when its own request ends.
- Metric `frontend_currency_cache_total{op="supported|convert",result="hit|miss|shared"}` (`shared` = joined a call already in flight).
- Measured with a counting fake client through the real home handler (`TestCurrencyCache_CallsPerListingPage`, sample catalog, 24 cards per page): one listing page asked for 1 supported-currencies lookup and 24 conversions (25 RPCs before the cache, every request). Now the first (cold) request makes 1 + 23 RPCs (two cards cost the same) and the following requests 0, until the 60 s TTL ends. A cold page still costs about 24 RPCs: removing that needs a batch or rate RPC in currency-service (not done, additive proto change, server first).
- Limits: per replica (each replica warms its own cache), a rate change in currency-service shows up after at most 60 s, a cold page after a restart or a TTL still fans out.

**Product cache** (`cmd/server/product_cache.go`, in-process, per replica, no env switches): the catalog has no batch RPC and none was added, so the one-`GetProduct`-per-id lookups that repeat on every page are cached instead: the cart lines (the header cart count is on every page, the cart page lists them), the recommended products, and the products of a cart at sign-in are fetched in parallel (`fetchProducts`), the first two through the cache.
- 30 seconds per product (`productCacheTTL`), at most 1024 products (stale first, a map full of live ones is cleared), concurrent lookups of one id share one RPC (same code as the currency cache, `ttlCache`), injected clock. A `NotFound` is kept for the same 30 s (a cart line whose product left the catalog would otherwise cost one RPC per request for the 48 h of the cookie); any other error is never cached. Callers get a copy.
- Not cached on purpose: the product page's own product, add to cart, the review form and the cart merge at sign-in read the catalog directly.
- Metric `frontend_product_cache_total{op="product",result="hit|miss|shared"}`.
- Limits: per replica; a price, name or stock change in the catalog shows in the header count and on the cart page after at most 30 s (the product page shows it at once; checkout charges the catalog's current price either way; with inventory-service on, the stock on the cart page is live, without it the catalog's stock is up to 30 s old).
- Measured: see "RPC and latency budget per page".

## Money display

`renderMoney` (`cmd/server/handlers.go`) rounds to the NEAREST minor unit (half up on the magnitude, nanos carried into the units, no overflow up to the int64 range) and shows no decimals for JPY (`currencyDecimals`; the other whitelisted currencies show two). Before it truncated the nanos, which showed 21 of the first 40 seed products one cent low (29.99 as $29.98) because currency-service floors its answers. Every amount on a page goes through it (listing, product, cart lines, shipping, total, order pages), and the callers sum exact units/nanos first (`money.Sum`, `money.MultiplySlow`) and render once, so a displayed total is the rounding of the exact total. Limits: in a non-USD shop the unit price shown can have sub-cent nanos, so "qty x displayed unit" can differ by a cent from the displayed line (the exact line is what checkout charges); the confirmation e-mail is rendered by email-service with its own rules (two decimals for every currency, a code after the amount, thousands separators).

## Container image

Multi-stage [`Dockerfile`](Dockerfile):

| Stage | Base | What happens |
|---|---|---|
| builder | `golang:1.26-alpine@sha256:ecb67f98...` | `go mod download`, `go build -ldflags="-s -w -X ...obs.Version/Commit/BuildTime" -o /bin/frontend ./cmd/server` (`CGO_ENABLED=0`; target arch = builder's arch) |
| runtime | `alpine:3.24@sha256:f59abe65...` | `apk upgrade` (the pinned image has HIGH findings in busybox and openssl that the package repository already fixes; remove it once Alpine publishes a fixed image), then binary + `templates/` + `static/` under `/app`; adds `ca-certificates` |

- **Entrypoint:** `./frontend` (working dir `/app` — templates and static files are loaded by relative path, so don't change the working dir).
- **User:** numeric `USER 10001:10001` (`appuser`/`appgroup`, created with these fixed ids; `id` in the container prints `uid=10001(appuser) gid=10001(appgroup)`). Build args `SERVICE_VERSION` (default `dev`) and `SERVICE_COMMIT` (default `unknown`) set the OCI labels `version`/`revision` (plus `source`, `licenses=Apache-2.0`) and the ENV of the same names.
- **Base images** are pinned by tag and digest (the multi-arch index digests of 2026-11-22, `Dockerfile`); Dependabot's docker ecosystem refreshes them.
- **EXPOSE:** `8080`.
- **Docker `HEALTHCHECK`:** exec form `["/app/frontend", "healthcheck"]` (no shell, no `wget`): the subcommand does `GET http://127.0.0.1:${PORT:-8080}${BASE_URL}/healthz` with a 3 s limit and exits 0 only for `200`. Run locally: `frontend healthcheck`.
- **Image size:** 76.3 MB for `platform-demo/frontend:local` (`docker images`, built 2026-11-22 from the final tree; `static/` alone is 17 MB because of the product photos).
- The repo root may contain a compiled `server` binary (git-ignored) — it is not used by the image.

## Kubernetes deployment notes

**Workload:** stateless `Deployment`; scale freely (sessions are in a cookie, carts in `cart-service`; no sticky sessions required). This is the one workload that needs external exposure.

**Ports to declare**

| Name | Port | Protocol | Expose via Service? |
|---|---|---|---|
| `http` | `8080` | TCP (HTTP/1.1) | Yes — Service port `80` → `8080`; front it with an Ingress / Gateway / LoadBalancer |
| `metrics` | `9090` | TCP (HTTP/1.1) | Prometheus `/metrics` (was `9464`; a chart that still declares or probes `9464` must change). Also pushed over OTLP |

**Exposure:** serve over **HTTPS** (see cookie gotcha). Ingress `Service` target is `frontend:80` → pod `8080`. If you use a sub-path ingress, also set `BASE_URL` to match. Set the NetworkPolicy so that only the ingress controller can reach `8080`.

**Probes**

```yaml
startupProbe:
  httpGet: { path: /healthz, port: 8080 }
  periodSeconds: 2
  failureThreshold: 15
readinessProbe:
  httpGet: { path: /readyz, port: 8080 }
  periodSeconds: 5
livenessProbe:
  httpGet: { path: /healthz, port: 8080 }
  periodSeconds: 10
  failureThreshold: 3
```

`/healthz` is static; `/readyz` reflects the three backends every page needs (catalogue, currency, cart). With `BASE_URL` set, the paths carry that prefix. Pod startup is near-instant. Not run in a cluster: the paths are new, the chart in `platform-demo-helm` still has to be switched.

**Security context**

```yaml
securityContext:
  runAsNonRoot: true
  runAsUser: 10001
  runAsGroup: 10001
  readOnlyRootFilesystem: true       # nothing is written at runtime
  allowPrivilegeEscalation: false
  capabilities: { drop: ["ALL"] }
```

**Resources** — requests sized from measured idle usage in the test stack (see the chart's `values.yaml` for limits):

```yaml
resources:
  requests: { cpu: 100m, memory: 48Mi }
  limits:   { cpu: "500m", memory: 192Mi }
```

**Config / secrets:** no secrets. Service addresses, observability endpoints and branding vars belong in values → env. Set `OTEL_LOGS_EXPORTER=none` where a collector reads stdout (the logs would be stored twice otherwise).

**Shutdown:** `terminationGracePeriodSeconds: 36` (preStop sleep 5 s, drain 25 s, telemetry flush 4 s, margin 2 s; see [Operations](docs/operations.md#shutdown)). The chart's 30 s is too short for this release: a pod terminated while it is placing an order would be killed before the order page is answered. Where a mesh or gateway sits in front, its timeout for the frontend (planned 35 s) stays above the 25 s drain.

**Telemetry:** OTLP/gRPC to Alloy (`global.monitoring.otlpEndpoint`), profiles to Alloy `:4040`. Metrics carry `job="frontend"` and `instance=<pod>`; the same series are also available by scraping the `metrics` port (`9090`); whether the Helm chart declares a scrape annotation or `ServiceMonitor` for it was not checked.

**Helm chart:** [`platform-demo-helm/frontend`](https://github.com/platform-boutique/platform-demo-helm/tree/main/frontend) (built on the shared `platform-common` library chart). It ships with HA defaults — 2 replicas,
HPA, PodDisruptionBudget, topology spread, NetworkPolicy, restricted pod security context, probes and the full env contract (see Configuration) —
and was verified under the `restricted` Pod Security Standard on the earlier local 3-node kind cluster (since retired). The platform now targets AWS EKS, where this chart has not been deployed or verified yet.

**Deployment and admission policies:** Argo CD deploys the chart from `platform-demo-helm` (`envs/<env>/values/frontend.yaml` pins the image digest; promotion is a pull request). In the cluster Kyverno enforces, for this service: pods named `app.kubernetes.io/name: frontend` that run under the ServiceAccount of the same name (Cilium derives the network identity from that label), an image from this repository pinned by digest and signed by our release pipeline, a read-only root filesystem, resource requests and a memory limit, readiness and liveness probes and no API token. The Helm CI evaluates the rendered chart against these policies before merge; see [`platform-demo-helm/policies`](https://github.com/platform-boutique/platform-demo-helm/tree/main/policies).

## Observability

| Signal | Implementation | Destination |
|---|---|---|
| **Traces** | OpenTelemetry (`otelhttp` handlers), OTLP/gRPC exporter (batch processor, queue bounded at 2048), W3C TraceContext + Baggage propagated to every downstream call. Sampler from `OTEL_TRACES_SAMPLER` (SDK default `parentbased_always_on`) | Alloy `:4317` -> Tempo |
| **Metrics** | `prometheus/client_golang` registry: `http_requests_total`, `http_request_duration_seconds` (buckets 1 ms ... 10 s), `http_requests_in_flight`, labelled `method`, `route`, `status_code`, `frontend_currency_cache_total`, plus Go runtime/process collectors. Served as Prometheus text on `:9090/metrics` (`METRICS_PORT`) and, because the same registry is bridged into OpenTelemetry, also pushed over OTLP every 15 s (metric names identical). Plus `build_info{service,version,commit} 1` | Alloy scrapes `:9090` -> Mimir |
| **Logs** | `logrus`, one JSON object per line on stdout, plus an OTLP/gRPC hook (`otellogrus`, not with `OTEL_LOGS_EXPORTER=none`) at the `LOG_LEVEL` (default `info`; it used to be fixed at `debug`); the `request_id` is the id the error page footer shows. One access line `request complete` (path, method, status, bytes, `took_ms`) per request at `info`, `debug` for assets and probes; `request started` and the handlers' detail lines are `debug`. Handlers log through the request logger (`ctxKeyLog`), which carries the request's context, so every handler line has `trace_id`/`span_id` while telemetry is on (the span only exists with an OTLP endpoint). `session` is a short SHA-256 fingerprint of the session cookie, never the cookie; error text and the request path are scrubbed of e-mail addresses (also written `%40`) and card-like numbers before they are logged; no passwords or tokens are logged. Library output (OpenTelemetry SDK errors, Go's standard `log` such as net/http's) goes through the same logger | stdout -> node collector -> Loki (cluster); OTLP -> Alloy -> Loki (local stack) |
| **Profiles** | Pyroscope Go SDK (CPU, alloc/in-use objects and space, goroutines, mutex, block), only with `PYROSCOPE_ADDR`; tags `service_name`, `version`, `environment` | Pyroscope |
| **Browser (RUM)** | Grafana Faro Web SDK + Web Tracing in the page, only when `FARO_COLLECTOR_URL` is set: web vitals, errors, page views, fetch/XHR (htmx) traces linked to the server span of the page | Alloy `faro.receiver` -> Loki / Tempo. See README "RUM (Grafana Faro)" |

**Telemetry contract** (the code is `internal/obs`, the same package in every Go service): telemetry is on only if `OTEL_EXPORTER_OTLP_ENDPOINT` is a valid absolute http(s) URL; `OTEL_SDK_DISABLED=true` forces everything off (profiling too); profiling only with `PYROSCOPE_ADDR`; `OTEL_LOGS_EXPORTER=none` stops only the log push (no log exporter, provider or hook; traces, metrics and profiles are unchanged). Start never waits for the collector (the exporters connect in the background) and on SIGTERM the flush is cut off after 4 s, so a blackholed collector cannot hold the process (unit-tested with a listener that never answers: start and shutdown both return within the bound).

**Resource attributes** on every signal: `service.name` (`OTEL_SERVICE_NAME`, default `frontend`), `service.version` (`SERVICE_VERSION`, else build info, else `dev`), `service.namespace=everly`, `deployment.environment` (`DEPLOYMENT_ENVIRONMENT`, default `local`), `service.instance.id` (hostname). `OTEL_RESOURCE_ATTRIBUTES` is applied last.

**Span names.** The server span is named `METHOD <route template>` (for example `GET /product/{id}`, `POST /cart`) with the attribute `http.route`, never the raw path: it starts as the method only and is renamed when the router matched. A request no route matches keeps the name `GET`, so a scanner walking paths cannot create a span name per path. The span also carries `request_id`, the id of the request's log lines and of the error page footer. Tested with an in-memory recorder through the real handler stack (`cmd/server/spans_test.go`); not looked at in Tempo.

**Log shape** (one shape for all services): `timestamp` (RFC 3339, UTC, milliseconds), `severity` (`debug`, `info`, `warning`, `error`), `message`, `service`, `version`, `trace_id` and `span_id` (hex, only while a valid span is active, never empty or all zeros), `request_id` (when the caller sent one), `error` (string, on errors), `stack` (string, with newlines inside the JSON string: the stack trace of an error that carries one and of a panic), plus the call's own fields (for example `order_id`). Level from `LOG_LEVEL`. `trace_id`/`span_id` come from the context of the log call: handlers and clients log with `log.WithContext(ctx)`, the formatter reads the span from it. Calls without a request context (startup, shutdown) have no ids. No card data, tokens or e-mail addresses are logged.

**Startup and version**: the first line is `message: "starting"` with `version`, `commit` and `environment`; `version`/`commit` come from `SERVICE_VERSION`, ldflags `-X <module>/internal/obs.Version=` / `.Commit=` / `.BuildTime=` (the Dockerfile sets them from the build args `SERVICE_VERSION`, `SERVICE_COMMIT`, `BUILD_TIME`; without them an image reports `version: "dev"`, `commit: "unknown"`), or the VCS data Go embeds. An uncaught panic in `main` is one JSON line (`message: "panic"`, `error`, `stack`) and exit code 2, without the runtime's multi-line dump; a panic in a request handler is logged the same way (`message: "panic in a request handler"`, `error`, `stack`, `request_id`) and answered `500` while the server goes on (`recoverPanics` in `cmd/server/middleware.go`); a startup error is one JSON error line, exit 1. A request error (`request error`) carries its stack trace in `stack`, not in `error`.

**Shutdown**: SIGTERM/SIGINT stops accepting, drains in-flight requests for at most 25 s (`drainTimeout`; the longest page, placing an order, can take 23 s), then flushes telemetry (cut off after 4 s). A pod with nothing in flight is gone at once and exits inside 10 s even with an unreachable collector. The pod needs `terminationGracePeriodSeconds: 36` (see Kubernetes). **pprof** is off. `PPROF_ADDR=127.0.0.1:6060` starts a separate listener; it is never on the metrics port.

Every series carries `job="frontend"` (from `service.name`) and `instance=<pod name>` (`service.instance.id`), which is what the Grafana dashboards select on. Logs land in Loki with `service_name="frontend"` and trace/span ids, so a log line links to its trace.

**Verification status** (observability step 3): unit-tested (`go test ./cmd/... ./internal/...`: env matrix, log shape with and without a span, PII scrubbing, resource attributes, blackholed-collector bound) and the binary was run with a blackholed OTLP/Pyroscope endpoint (SIGTERM exit in about 4 s, `build_info` on the metrics port). Not run: the compose stack, a live collector, Faro against the new build, the e2e suites, an image build.

## RUM (Grafana Faro)

Real-user monitoring of the browser with the Grafana Faro Web SDK. **Off unless `FARO_COLLECTOR_URL` is set**: then the pages carry no Faro script, no config block and no `traceparent` meta tag, and nothing else changes. Built as plain static files like htmx: no npm, no build step, no TypeScript in the repo or the image.

**What it does** (with a collector URL set):

- `templates/header.html` renders a JSON data block (`<script type="application/json" id="faro-config">`, encoded by `html/template`, so a hostile app name or version cannot end the block), the two vendored bundles and `/static/js/faro-init.js` (plain JS, commented). The server adds **no inline executable script** for Faro. The page's own two inline theme scripts and the `onchange` of the currency select were there before and are unchanged.
- `faro-init.js` starts Faro with: web vitals, navigation and resource timings, uncaught errors, `console.error`/`warn`, one `page_view` event per page, fetch/XHR tracing, a `documentLoad` span, and the htmx failure events below.
- **Traces tie to the server.** When the request has a valid, sampled span made by this process (otelhttp is the outermost middleware, so it exists while the template renders), the head carries `<meta name="traceparent" content="00-<trace id>-<span id>-<flags>">`. The browser's `documentLoad` span is the child of that server span, so Tempo shows browser and Go server as one trace. No span (telemetry off, `OTEL_EXPORTER_OTLP_ENDPOINT` unset, span not sampled, or a remote parent only): no meta tag, `documentLoad` starts its own trace. htmx requests are same-origin XHR and carry a W3C `traceparent` header, so the server span of a fragment or a poll is a child of the browser's request span. `propagateTraceHeaderCorsUrls` is empty: **no other origin ever gets a trace header** (checked in the browser test with a request to another origin). With a sampled-out session no header is sent at all (`omitTraceContextForUnsampledSessions`), so lowering the sample rate does not silently drop the server's traces.
- **Shop session.** Faro's session carries the attributes `shop_session_id` (the session id the footer prints; the cookie itself stays `HttpOnly`, the value comes from the config block, not from `document.cookie`) and `shop_user_signed_in` (`"true"`/`"false"`: Faro attributes are strings; never the user id, name or e-mail). The Faro session is sticky (`persistent`), so the pages of a visit are one session even though each page is a full load.
- **htmx failures:** `htmx:responseError` pushes the event `htmx_response_error` and `htmx:sendError` `htmx_send_error`, each with `status` (`0` for a send error) and `path` only (no query string, ids removed, never the response body).
- **Version, name, environment:** `FARO_APP_VERSION` defaults to the server's version (`SERVICE_VERSION`, else the Go build info, else `dev`); set it from the image tag.

**Configuration** (all optional; also in the table under "Configuration"):

| Variable | Default | |
|---|---|---|
| `FARO_COLLECTOR_URL` | empty = off | `http://` or `https://` URL the **browser** can reach (Alloy `faro.receiver`, its CORS list must allow the shop's origin). Anything else (other scheme, no host, credentials) stops the process at start with a clear message |
| `FARO_APP_NAME` | `everly-frontend` | `app.name` |
| `FARO_APP_VERSION` | `SERVICE_VERSION`, else build info, else `dev` | `app.version` |
| `FARO_ENV` | `local` | `app.environment` |
| `FARO_SESSION_SAMPLE_RATE` | `1` | 0..1, share of sessions that report; checked at start |

There is **no `Content-Security-Policy` header** in the app (nothing sets one), so nothing was changed there. A policy later needs `script-src 'self'` plus `connect-src` for the collector origin, and would first have to replace the page's existing inline theme scripts and the `onchange` attribute.

**Vendored files** (`static/js/vendor/faro/`, served by the existing `/static/` handler):

| File | Package / version | sha256 |
|---|---|---|
| `faro-web-sdk.iife.js` | `@grafana/faro-web-sdk` 2.13.0 (`dist/bundle/faro-web-sdk.iife.js`, global `GrafanaFaroWebSdk`) | `85741c45fd1fd4875c5f25a95a7940e1171ea11e308a83d88fd5f3a5dcab8c1c` |
| `faro-web-tracing.iife.js` | `@grafana/faro-web-tracing` 2.13.0 (`dist/bundle/faro-web-tracing.iife.js`, global `GrafanaFaroWebTracing`, needs the SDK first) | `8ca0f7dcc4d500d57ad88885e8dbe059a4d013fbfb98875fbf6b97eebec6b478` |
| `LICENSE` | Apache-2.0 (same text in both packages) | `c71d239df91726fc519c6eb72d318ec65820627232b2f796219e87dcf35d0ab4` |

Source: `npm pack` of both packages (registry integrity `sha512-k/vZL73Ii4PR6IyhyZZU/wWAlLL8HyPQ1re9CFyyIN2bXuX5b0dTYTLBHlEAK3oGqi7Nj/jGwKXoM27BNLPLuQ==` for the SDK, `sha512-HANZzP3i3L5LF3B5JrktQ94iCmCm9oqv7HfgGyuxRI3c/yoHQzz7/qJu7iflo8cJrwrdAco2vIHsljgFNeuwWA==` for tracing; tarball sha256 `ff56eb27fc207b969299b1c3fa6e51a6ce5adb3f9473d36fea913adb8b8d9042` and `b663991c4c0cb7071fcbe3f40bf62e7b9737eab9b37eb9d2e51e87c37b63edfb`), extracted in an empty directory with no scripts run (a second download after a restart gave byte-identical files); only the bundle files and the LICENSE were copied, byte for byte (the `.map` files and the `//# sourceMappingURL` comment at the end of each bundle were left as published, the maps are not shipped, so browser dev tools report a missing map, harmless). 2.13.0 was published 2026-10-22, the newest release at the time (2026-11-01), 10 days old. A Go test pins the three hashes. To update: `npm pack @grafana/faro-web-sdk@<v> @grafana/faro-web-tracing@<v>` into a new empty directory, copy the same three files, update the hashes here and in `cmd/server/faro_test.go`, run `tests/faro/run.sh`.

The tracing bundle's default instrumentations are fetch and XHR only: **Faro 2.13 has no document-load instrumentation** (not in the bundle, not among the package's dependencies, and OpenTelemetry's needs a JavaScript build), so `faro-init.js` records the `documentLoad` span itself through `faro.api.getOTEL()` (start of navigation to the end of the load event, attribute `http.url`).

**Privacy.** Before anything leaves the browser, `beforeSend` in `faro-init.js` walks every string of the item (page url, span attributes, events, error messages, stack traces) and blanks the VALUE of `?q=` (the search text: `/?q=` stays) and `?order=`, and replaces the id in `/orders/<id>` and `/emails/<id>` with `:id`. If scrubbing fails the item is dropped. Form fields are never read (Faro has no such instrumentation on and the script has none); the page title is not sent; the session cookie is not read. The server itself still sees every URL, as always. A trace id and the shop session id are the only identifiers added.

**Run the browser check** (needs the compose stack up, Docker, Go, Node, Playwright with Chromium; `PLAYWRIGHT_DIR` defaults to `platform-demo/local`):

```
tests/faro/run.sh
```

It builds `frontend:faro-test`, starts `faro-test-fe` (compose network, the compose frontend's environment read with `docker inspect`, published on `127.0.0.1:8091`) and `faro-test-sink` (a throwaway OTLP/gRPC trace sink, `tests/faro/otlpsink`), runs `faro-check.mjs` with a fake collector on the host (`:8092`) in three passes (Faro + telemetry, Faro without telemetry as in compose, Faro off) and checks that a bad `FARO_COLLECTOR_URL` stops the process; the containers are removed at the end. It places one real order in the running shop. The Go tests (`cmd/server/faro_test.go`) run with the normal suite: settings validation, on/off rendering, JSON escaping, the traceparent rules against a real otelhttp handler with an in-memory recorder, no extra inline script, the vendored files served with a JavaScript content type and the pinned hashes.

**Limits.**

- A navigation by htmx (paging, search, the order poll) is a request, not a page view: no `page_view` event, no new session; only full page loads are page views. From the landing page the server answers an htmx search or paging request with `HX-Redirect` (a full load), which unloads the page: the request's span is then usually lost.
- Faro exports spans in batches one second after they end and the SDK does not flush them when the page is left: a page left within about a second can lose its `documentLoad` span (events and measurements are flushed). The check waits for that.
- Sampling: a sampled-out session sends nothing and no trace header; the choice is per session at its start.
- Ad blockers and privacy extensions can block the collector or the scripts; the shop then simply runs without RUM. The collector must allow the shop's origin by CORS and accept the `x-faro-session-id` and `Idempotency-Key` request headers.

**Checked:** the Go tests, `node --check static/js/faro-init.js` and `tests/faro/run.sh` against a real Chromium (headless, Playwright): all assertions in the three passes pass (the list is at the top of `tests/faro/faro-check.mjs`). **Not run:** a real Alloy `faro.receiver` or Grafana (the collector in the check is a fake that records the payloads), any browser other than Chromium, a signed-in visitor (the attribute is checked as `"false"` in the browser; `"true"` only in a Go test), a sample rate below 1 in a browser, the image on Kubernetes.

## Content-Security-Policy

A Content-Security-Policy for the pages, **report-only by default**: the browser reports what the policy would have blocked and blocks nothing. `CSP_MODE=report-only` (default, also for an empty value), `enforce` (blocking `Content-Security-Policy` header) or `off` (no header); any other value stops the process at start. Assets, probes and `/csp-report` itself get no policy header (they are not documents); every page, including error pages and 404s, does.

```
default-src 'self'; script-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline';
img-src 'self' data:; font-src 'self'; connect-src 'self' <origin of FARO_COLLECTOR_URL>;
object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; report-uri /csp-report
```

- **Scripts and style elements are strict.** The pages had two inline scripts and one inline `onchange`; they are now files (`static/js/theme-init.js`, blocking in the head so the theme is applied before the first paint, and `static/js/shell.js`, deferred: theme toggle and the currency select). htmx would add an inline `<style>` element for its indicator: turned off with `"includeIndicatorStyles":false` in the `htmx-config` meta tag (the page's CSS styles `.htmx-request` itself). The Faro settings are a JSON data block (`<script type="application/json">`), which the policy does not treat as script. A Go test (`TestCSP_TemplatesAndScriptsAreStrictPolicyClean`) fails when a template gets an inline script, an inline event handler, a `<style>` element or a `javascript:` URL.
- **One exception: style attributes** (`style-src-attr 'unsafe-inline'`): the rating bars and stars set a `width` in a `style` attribute. Style attributes cannot run code; the exception is limited to attributes, not to `<style>` elements.
- **Faro keeps working.** The collector (`FARO_COLLECTOR_URL`, where the browser posts its payloads, e.g. `http://localhost:12347` in the local stack) is the one extra origin in `connect-src` (scheme and host only, not the path). Everything else Faro does is same-origin (the `traceparent` header of htmx requests, the scripts under `/static/js/vendor/faro/`). In a real Chromium the Faro SDK and tracing bundle caused no violation and its payloads reached the collector with the policy in both modes (below).
- **The mailbox iframe** (`/emails/{id}`) is a sandboxed `srcdoc` that inherits the policy; the mails of email-service use inline `style=` attributes only (no `<style>`, no `http`, see its rendering test), so they are covered by the attribute exception. Not run in a browser (see "Not run").
- **Reports** go to `POST /csp-report` of this service (`report-uri`; the receiver also reads the Reporting API format, so a later `report-to` needs no server change, but only `report-uri` was verified: in the headless Chromium used here the batched `report-to` reports were not delivered within the test window). Each report is counted in `frontend_csp_reports_total{directive}` (the label is a known directive name or `other`, never client text) and, for at most 10 reports per 10 s, logged as one `warning` line `content security policy violation reported by a browser` with `csp.directive`, `csp.blocked`, `csp.document`, `csp.source`, `csp.line`, `csp.disposition` (URLs reduced to scheme, host and path: no query string, 200 characters at most). A report body larger than 16 KiB is refused. In Grafana: Loki `{service_name="frontend"} |= "content security policy violation"` and the counter above.
- **Going to `enforce`:** run report-only in the target environment for a while, watch the counter and the log line (browser extensions produce `blocked=inline`/`eval` noise from their own injected code; look at `csp.source` and `csp.document`), fix what the application causes, then set `CSP_MODE=enforce` (a Helm value of the deployment, not part of this repository). Rolling back is `CSP_MODE=report-only` or `off`.
- **Checked** (2026-11-22): `go test -race` (policy text, Faro origin, header per mode and path, the real handler stack, both report formats, log budget with an injected clock, rejects, template and script sources) and `tests/faro/csp-check.mjs` against the real handler stack on the host (a throwaway Go test server over the in-process fakes, Faro on with a fake collector) in Chromium with Playwright: `report-only` and `enforce` both end with zero `securitypolicyviolation` events on the home, product and cart pages, theme toggle, theme memory, currency select and htmx paging working, 25 Faro payloads at the collector, and an injected inline script reported (and, in `enforce`, not run). One real browser report reached `/csp-report` and was logged. **Not run:** the container image, the local compose/Grafana stack and the Faro collector of Alloy (the collector in the check is a fake), a browser other than Chromium, a signed-in visitor, the mailbox page, `report-to` delivery, the Helm deployment.

## Running locally

Requirements: Go 1.26 (`go.mod` says `go 1.26.11`; with an older local Go use `GOTOOLCHAIN=auto`), Docker, and the seven backend services reachable (the quickest way is `platform-demo-observability/docker-compose.yaml`).

```bash
# from source (note: entrypoint is ./cmd/server)
export PRODUCT_CATALOG_SERVICE_ADDR=localhost:3550 CURRENCY_SERVICE_ADDR=localhost:7000 \
       CART_SERVICE_ADDR=localhost:7070 RECOMMENDATION_SERVICE_ADDR=localhost:8081 \
       CHECKOUT_SERVICE_ADDR=localhost:5050 SHIPPING_SERVICE_ADDR=localhost:50051 \
       AD_SERVICE_ADDR=localhost:9555
go run ./cmd/server          # http://localhost:8080

# via Docker
docker build -t frontend .
docker run --rm -p 8080:8080 -p 9090:9090 \
  -e PRODUCT_CATALOG_SERVICE_ADDR=product-catalog-service:3550 \
  -e CURRENCY_SERVICE_ADDR=currency-service:7000 \
  -e CART_SERVICE_ADDR=cart-service:7070 \
  -e RECOMMENDATION_SERVICE_ADDR=recommendation-service:8080 \
  -e CHECKOUT_SERVICE_ADDR=checkout-service:5050 \
  -e SHIPPING_SERVICE_ADDR=shipping-service:50051 \
  -e AD_SERVICE_ADDR=ad-service:9555 \
  frontend

go test ./...

curl -s localhost:8080/healthz             # ok
curl -s localhost:8080/readyz              # ok, or 503 "not ready: ..." while a backend is down
curl -s localhost:8080/version            # {"service":"frontend","version":...}
curl -s localhost:9090/metrics | grep http_requests_total
```

Browsing to `http://localhost:8080` works with the `Secure` cookies because browsers treat `localhost` as a secure context.

## Develop

Requirements: Go 1.26 (`GOTOOLCHAIN=auto` fetches the `go.mod` version; the host has Go 1.22), Docker for the image, Python 3.12 for the docs check. The commands below are the ones the shared pipeline (`platform-demo-workflows`) runs, so a failure can be reproduced without pushing.

| Step | Command | Result |
|---|---|---|
| Format | `gofmt -l .` | 2026-11-22: run on the final tree, no files listed; 2026-12-22 (branch `final/frontend`): no files listed |
| Vet and unit tests | `go vet ./... && go test -race -count=1 ./...` | 2026-11-22: run on the final tree, passed (4 packages with tests, `-race`); the obs test `TestGRPCRequestPathLogsCarryTraceIDs` 50 times with `-race`: passed; coverage with `-cover`: cmd/server 89.4%, internal/obs 88.2%, internal/validator 36.4%, money 68.8% (reported here only: the pipeline does not print it, no gate); 2026-12-22: passed, 574 tests with `-race`, coverage cmd/server 89.6%, internal/obs 87.1% |
| Lint | `golangci-lint run ./...` (the repo's `.golangci.yaml`; CI pins golangci-lint v2.14.0) | 2026-11-22: run with golangci-lint v2.14.0 (docker image) with `--build-tags e2e --max-same-issues 0` (covers all files): 0 issues, after fixing 3 `errcheck` findings in `cmd/server/budget_test.go` and the unchecked `resp.Body.Close` calls in `tests/e2e`; the run without the tag was not repeated after the fix; 2026-12-22: golangci-lint v2.14.0 with `--build-tags e2e --max-same-issues 0`: 0 issues |
| Vulnerabilities and security | `govulncheck ./...`, `gosec -exclude-generated ./...` | 2026-11-22: govulncheck: no vulnerabilities; gosec: 0 issues (34 files); 2026-12-22: gosec 0 issues (35 files); govulncheck (Go 1.26.12): 1 vulnerability reached, GO-2026-7052 in `golang.org/x/net` v0.62.0 (fixed in v0.64.0) through `tests/faro/otlpsink`, not through the service, and 1 more in imported packages that the code does not call; not changed here |
| Vet with the e2e tag | `go vet -tags e2e ./...` | 2026-11-22: run, no findings |
| End-to-end tests | `FRONTEND_ADDR=http://localhost:8080 go test -tags e2e ./tests/e2e/` against a running shop (not run by CI; `FRONTEND_ADDR` needs the `http://` scheme) | 2026-11-22: run against the whole local shop with the final image, 16 tests passed |
| Faro check in a real browser | `tests/faro/run.sh` (needs the compose stack, Node and Playwright; places one real order) | 2026-11-22: run against the whole shop with the final image, all four parts passed (Faro and server telemetry on, telemetry off, Faro off, a bad `FARO_COLLECTOR_URL` stops the start). The paging wait of `faro-check.mjs` was registered after the click and missed a fast answer (failed with telemetry on); it is now registered before the click, and `run.sh` pass 1 sets `OTEL_SDK_DISABLED=false` (the compose environment switches telemetry off) |
| CSP in a real browser | `tests/faro/csp-check.mjs` against a running frontend with Faro on (`MODE=report-only` or `MODE=enforce`; Node and Playwright with Chromium, no other part of the stack) | 2026-11-22: run against the final container image on the shop network (real backends), both modes: all checks passed, zero violations on the pages checked; the only report was the deliberate control script. The shop home, a product page and the cart (headless Chromium via the stack frontend) carry the `Content-Security-Policy-Report-Only` header and raised no violation event and no console error |
| Colour contrast | `python3 -I tools/check-contrast.py` | 2026-11-22: run, all pairs pass |
| Proto | the `protoc` commands for the order, user, inventory and mailbox contracts are in the README sections Orders, Accounts, Live stock and Mailbox (protoc 3.21.12, protoc-gen-go 1.36.11, protoc-gen-go-grpc 1.6.1); `demo.proto` and `reviews.proto` are in `proto/`, stubs in `genproto/` | not run. Changes are additive only, server first |
| gRPC contract (golden) | `go test ./cmd/server -run TestGRPCContract_Golden` (part of the unit tests; update on purpose with `-update-contract`) | 2026-11-22: run, passed |
| Image | `docker build --platform linux/amd64 -t platform-demo/frontend:local .` | 2026-11-22: built (amd64, base images by digest), 76.3 MB, user 10001:10001, exec-form HEALTHCHECK, healthy in the shop; 2026-12-22: built again with the `apk upgrade` step, 87.2 MB |
| Image scan | `trivy image --severity CRITICAL,HIGH --exit-code 1 platform-demo/frontend:local` | 2026-11-22: Trivy 0.76.1, exit 0, CRITICAL/HIGH 0 in the alpine 3.24.4 packages and in the Go binary; 2026-12-22: Trivy exit 1: Alpine packages 0 HIGH (13 HIGH without `apk upgrade`), Go binary 5 HIGH since new advisories (Go 1.26.11 standard library CVE-2026-97044, -97048, -97049, -97053, fixed in Go 1.26.12; `golang.org/x/net` v0.62.0 CVE-2026-97044, fixed in v0.64.0); the toolchain and module are not changed here |
| Console log check | `python3 local/check-logs.py --container NAME --as frontend` (workspace script, not in Git) | 2026-12-22: one container per scenario against the whole shop with Alloy, Loki and Tempo: start-up, normal traffic (`smoke.sh` and visitor input in URLs), collector stopped for 90 s, missing environment, bad `FARO_COLLECTOR_URL`, port in use: all rules pass. The same run on `main` failed the JSON rule (OpenTelemetry export errors as plain text, 21 lines in 90 s) and the secret rule (e-mail address and card-like number in the path). `SIGQUIT` and `SIGABRT` still print the Go runtime's multi-line dump (not app code) |
| Log push off | `OTEL_LOGS_EXPORTER=none` with a live collector (`TestLogPushSwitch` uses a fake one) | 2026-12-22: two containers, same traffic: 68 OTLP log records in Loki with the push on, 0 with `none`; 20 traces in Tempo in both |
| Shutdown drain | SIGTERM during a `PlaceOrder` that waits for a paused checkout-service | 2026-12-22: `main` (5 s drain) closed the connection after 5.7 s, the client got no answer; this branch answered the `503` page after 15 s and exited 14 s after the signal |
| Secret scan | `pre-commit run --all-files` (`.pre-commit-config.yaml`, gitleaks) or `gitleaks git --redact` | 2026-11-22: gitleaks full history (126 commits): no leaks |
| Workflow lint | `actionlint` | 2026-11-21: run (actionlint 1.7.12), no findings |
| Docs | `mkdocs build --strict` (mkdocs 1.6.1 + mkdocs-techdocs-core 1.7.1, Python 3.12 venv) and the link check `python3 -I tools/check-md-links.py .` from `platform-demo-workflows` (relative links in `README.md` and `docs/`) | 2026-11-22: both passed (24 relative links in 18 pages, 0 broken); 2026-12-22: both passed (29 relative links in 19 pages, 0 broken) |
| Whole shop | `local/smoke.sh` with the final image in the compose stack | 2026-11-22: `SMOKE PASSED`, 87 steps, three runs in a row (done twice, 6 runs) |

## Project structure

```
├── cmd/server/
│   ├── main.go          # entrypoint: env wiring, gRPC dials, router, middleware chain, HTTP server
│   ├── health.go        # /healthz, /readyz, /version and the `healthcheck` subcommand
│   ├── handlers.go      # page handlers (home, product, cart, checkout, currency, logout, product-meta)
│   ├── rpc.go           # gRPC client helpers for each backend, with their deadlines
│   ├── ads.go           # ad context keys, click link, /ads/{id}/click with the local-path redirect check
│   ├── browse.go        # catalogue query parameters, paging, view models for catalog.html
│   ├── cart.go          # cart lines checked against the catalog (stale lines skipped), header count
│   ├── mailbox.go       # /emails and /emails/{id}: MailboxService client use, ownership guard, order-page link
│   ├── errors.go        # gRPC status -> error page mapping, cached department nav
│   ├── reviews.go       # review-service client use: rating summaries, review list, review form validation and POST handler
│   ├── middleware.go    # request logging + session-id cookie (not for /static, /favicon.ico, probes)
│   ├── static.go        # /static/* and /favicon.ico: cache headers, ETag/304, gzip for text types, no directory listing, no cookie
│   ├── currency_cache.go # in-process cache for currency-service (supported list, conversions), singleflight; the generic ttlCache
│   ├── product_cache.go # 30 s cache of GetProduct for cart lines and recommendations, NotFound kept, copies
│   ├── csp.go           # Content-Security-Policy header (CSP_MODE), POST /csp-report receiver
│   ├── otlp.go          # OTLP/gRPC setup: trace, metric (Prometheus bridge) and log (logrus hook) providers
│   ├── telemetry.go     # Prometheus HTTP metrics, /metrics server, route wrapping, Pyroscope
│   └── *_test.go        # unit tests for handlers, middleware, rpc helpers and telemetry; budget_test.go (RPCs per page), contract_test.go + testdata/grpc-contract.golden (gRPC contract), csp_test.go
├── tools/
│   └── check-contrast.py # WCAG contrast check of the colour tokens (stdlib Python)
├── internal/validator/  # form payload validation (go-playground/validator) + tests
├── money/               # Money arithmetic helpers + tests
├── genproto/            # generated gRPC stubs for all backend services (demo.pb.go, demo_grpc.pb.go; orders/, users/, inventory/ and mailbox/ are packages of their own)
├── templates/
│   ├── header.html, footer.html  # page shell: header (brand, nav, currency, theme toggle, cart), footer
│   ├── home.html, product.html, cart.html, order.html, error.html, account.html (sign in, register, account), mailbox.html (mail list, one mail)  # pages
│   ├── ad.html, recommendations.html  # shared blocks
│   ├── reviews.html     # stars, rating badge, reviews block, review items (htmx fragment), review form
│   ├── icons.html       # inline SVG brand mark and icons (no image files)
│   └── catalog.html     # department nav and tiles, search/sort toolbar, results fragment, pagination, product card
├── static/
│   ├── styles/          # styles.css (design tokens, light/dark, layout, components), cart.css, order.css, browse.css, reviews.css, orders.css, accounts.css, mailbox.css
│   ├── js/              # htmx.min.js (vendored), theme-init.js, shell.js, gallery.js, checkout.js, faro-init.js, vendor/faro/ (vendored Faro bundles)
│   ├── favicon.svg
│   └── img/products/    # product photos (webp), see "Product images"
├── tests/e2e/           # HTTP end-to-end tests (not run by CI; the kind-based job was removed)
├── tests/faro/          # real-browser check of the Faro RUM wiring (run.sh, not run by CI) and its throwaway OTLP sink; csp-check.mjs (Content-Security-Policy in a real browser)
├── .github/workflows/   # ci.yaml (pull requests, merge button), publish.yaml (image, dev/stage/prod promotion) - callers of platform-demo-workflows
├── Dockerfile
└── go.mod / go.sum / .golangci.yaml
```

## Checked for the audit fixes

Run: `GOTOOLCHAIN=auto go vet ./... && GOTOOLCHAIN=auto go test -race -count=1 ./...` and `golangci-lint run ./...` (v2.11.4, the repo's `.golangci.yaml`): clean. Each fix has a test that fails without it (stale cart lines, UTF-8 / long search text, status mapping and no leaks, htmx fragment shape and redirect, quantity above stock, empty ad list, hung backends, document titles, border contrast). The htmx swap (one `#catalog-results` and one `aria-live` after paging, scroll to the top of the results, title update, error message in `#page-alert`, no pushed URL on error, landing -> search loads the full page) was driven with headless Chromium (Playwright) against the real templates and static files over fake backends. Not run: `tests/e2e` (needs a live stack, only `go vet -tags e2e`), the container image of this version, a real cart-service with an old cart, axe/Lighthouse or a screen reader.

## Checked for the telemetry switches, static caching and the currency cache

Run (branch `feat/perf-and-otel`): `GOTOOLCHAIN=auto go vet ./...`, `GOTOOLCHAIN=auto go test -race -count=1 ./...` (all packages pass) and `golangci-lint run ./...` (v2.11.4, 0 issues). The built binary was started on the host with dummy backend addresses and `curl` showed the `/static/*` headers, the `304`, the gzip body, the `404` on `/static/` and `/static/img/products/`, and no `Set-Cookie`. **Not run:** the container image (no rebuild), a real browser (htmx partials, dark mode and the Faro scripts are covered only by the Go tests and by the unchanged files; `tests/faro/run.sh` was not re-run), the compose smoke test, a Convert against the real currency-service (the fake is a Go port of its algorithm), a load test, brotli, any CDN.

## Checked for the price display

Run on branch `fix/price-display`: `GOTOOLCHAIN=auto go vet ./...`, `GOTOOLCHAIN=auto go test -race -count=1 ./...` (all packages pass) and `golangci-lint run ./...`. Tests: table cases for rounding, the carry (0.999999999 to $1.00), half-cent edges, JPY, EUR/GBP/CAD/TRY; all 117 seed prices (copy in `cmd/server/testdata/seed-prices.json`, compared with the catalog repo's `products.json` when it sits next to this repo) render as their seed price in a USD shop with no conversion RPC and also after the service's one-nano-low answer; the cart page sums then renders in USD, EUR and JPY. **Not run:** a real currency-service, a browser, the image, the live shop.

## Checked for the remaining audit fixes (product cache, RPC budget, CSP, contract test)

Run on 2026-11-22 on branch `fix/frontend-rest`: `gofmt -l .` (empty), `GOTOOLCHAIN=auto go vet ./...` and `go vet -tags e2e ./...` (clean), `GOTOOLCHAIN=auto go test -race -count=1 ./...` (all packages pass), `python3 -I tools/check-contrast.py` (all pairs pass), `mkdocs build --strict` and the markdown link check (pass). Tests added: `budget_test.go` (RPCs per page, product cache: TTL with an injected clock, copies, `NotFound`, errors not cached, bound, singleflight), `csp_test.go` (policy, header per mode and path, both report formats, log budget, rejects, template sources), `contract_test.go` (golden gRPC contract, also run once with a changed golden line to see it fail). In a real Chromium (`tests/faro/csp-check.mjs`, both modes, over the real handler stack with in-process fakes) the pages, the theme toggle, the currency select, htmx paging and Faro run with zero policy violations; a real report reached `/csp-report`. **Not run in that round:** the container image, the compose stack and the Grafana stack (Faro against a real Alloy collector), a browser other than Chromium, a latency measurement against the real backends, the mailbox page in a browser, the Helm deployment.

## Known limitations

- `Secure` + `SameSite=Strict` cookies break carts over plain HTTP outside `localhost`.
- Liveness (`/healthz`) checks nothing; readiness (`/readyz`) looks only at the catalog, currency and cart connections, not at the other backends (deliberate).
- Reviews: no spam protection, rate limiting or moderation (anyone who can load a product page can post); the review author is a free-text name, not an account.
- Logs: what the Go runtime itself writes (fatal errors, `SIGQUIT`/`SIGABRT` dumps) is multi-line plain text; the collector has to join it. A panic in a goroutine that a handler starts (the page handlers fetch in parallel) is not caught by the recovery middleware and ends the process.
- Per-request gRPC calls have no retries; each has a deadline (3 s, 15 s for checkout, 100 ms for ads, see "Deadlines").
- Live stock is only as fresh as the page: another visitor can take the last item between the page and the order. The order itself is safe (checkout reserves all or nothing and answers `422 out of stock`); the cart has no quantity editor, so a line that became too big is fixed by emptying the cart and adding again.
- Product cache: the header cart count and the cart page can show a catalog change up to 30 s late (see "Performance"). A cold listing page still makes about 23 currency conversions (one RPC each, in parallel): removing that needs a batch or rate RPC in currency-service (additive proto change, server first, not done).
- Content-Security-Policy is report-only by default; it is not enforced anywhere until someone sets `CSP_MODE=enforce` after reading the reports of a real deployment. Style attributes are allowed (`style-src-attr 'unsafe-inline'`).
- `/setCurrency` redirects to the `Referer` header as is. (`/static/` directory listing and missing cache headers, found by the audit, are fixed, see the `/static/*` row.)

## Wide screens

The page container grows with the screen (1200 px up to 1359, 1440 px from 1360, 1680 px from 1720, 1960 px from 2200; `--container` in `static/styles/styles.css`), and the product and recommendation grids add columns with it (5 from 1360 px, 6 from 1720 px, 7 from 2200 px); the product gallery is up to 640 px wide from 1360 px. Phones and tablets are unchanged. Checked by hand with headless Chromium at 1920, 1440 and 390 px (home, product, cart/checkout with the United States and Germany); not run: 2200 px and wider, other browsers.
