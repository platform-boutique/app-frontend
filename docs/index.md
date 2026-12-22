# frontend

<div class="pd-hero" markdown>
<span class="pd-kicker">website · platform-demo</span>

The HTTP web storefront for the platform-demo e-commerce platform. It serves server-rendered HTML pages and static assets, keeps a session cookie per visitor, and fans out to seven backend gRPC services to build every page. It is the **only** component users (and ingress) talk to directly; everything else is internal.
</div>

<div class="pd-facts" markdown>
<div><span>Runtime</span><strong>Go 1.26</strong><small>Go</small></div>
<div><span>Listens on</span><strong>8080</strong><small>HTTP</small></div>
<div><span>State</span><strong>Stateless</strong></div>
<div><span>Image</span><strong>frontend</strong><small>mladenovskistefan/</small></div>
</div>

## Where it sits

Browsers talk to the storefront only; it fans out to the backends below. It calls `ad-service`, `cart-service`, `checkout-service`, `currency-service`, `product-catalog-service`, `recommendation-service`, `shipping-service` and, when configured, `review-service`, `order-service`, `user-service`, `inventory-service` and the mailbox of `email-service` (dotted).

```mermaid
flowchart LR
  frontend["<b>frontend</b><br/>8080 (HTTP)"]:::me
  frontend --> ad_service["ad-service"]
  frontend --> cart_service["cart-service"]
  frontend --> checkout_service["checkout-service"]
  frontend --> currency_service["currency-service"]
  frontend --> product_catalog_service["product-catalog-service"]
  frontend --> recommendation_service["recommendation-service"]
  frontend --> shipping_service["shipping-service"]
  frontend -.-> review_service["review-service"]
  frontend -.-> order_service["order-service"]
  frontend -.-> user_service["user-service"]
  frontend -.-> inventory_service["inventory-service"]
  frontend -.-> email_service["email-service"]
  browser(["Browser"]) --> frontend
  classDef me stroke-width:3px;
```

Pages: [architecture](architecture.md), [API](api.md), [configuration](configuration.md), [observability](observability.md), [operations](operations.md), [development](development.md), [decisions](adr/0001-server-rendered-html-with-htmx.md) (the latest: [logs from stdout](adr/0008-logs-from-stdout.md)).

## At a glance

| | |
|---|---|
| **Language / runtime** | Go 1.26 (`gorilla/mux`, `html/template`), static binary |
| **Image** | `mladenovskistefan/frontend` |
| **Protocol / port** | HTTP/1.1 on `8080` |
| **Metrics** | Prometheus `/metrics` on `9090` (`METRICS_PORT`), scraped by Alloy; the same registry is also pushed over OTLP/gRPC when an endpoint is set |
| **Health** | `GET /healthz` (liveness, `200 ok`, no dependency checks), `GET /readyz` (readiness: `200 ok` while the gRPC connections to product-catalog, currency and cart are READY, else `503 not ready: <names>`; 1.5 s limit), `GET /version` (JSON `service`, `version`, `commit`, `build_time`); `GET /_healthz` is the original liveness path and answers like `/healthz`. `frontend healthcheck` is the container probe |
| **State** | None server-side; session id lives in a browser cookie, carts live in `cart-service` |
| **Depends on (gRPC)** | `product-catalog-service`, `currency-service`, `cart-service`, `recommendation-service`, `checkout-service`, `shipping-service`, `ad-service` |
| **Called by** | Browsers / ingress / load generators |
| **Not used** | `payment-service` and `email-service` are only reached via `checkout-service`. `shopping-assistant-service` is **not** wired in |

## Find it elsewhere

<div class="pd-cards" markdown>
<div><h4><a href="https://argocd.platform-demo.click/applications/argocd/dev-frontend">Argo CD</a></h4><p>Sync and health of <code>dev-frontend</code>.</p></div>
<div><h4><a href="https://grafana.platform-demo.click/d/frontend-overview">Grafana</a></h4><p>Latency, traffic and errors (<code>frontend-overview</code>).</p></div>
<div><h4><a href="https://github.com/platform-boutique/app-frontend">Repository</a></h4><p>Source, pull requests and releases of <code>app-frontend</code>.</p></div>
</div>

!!! info "Part of the platform-demo platform"
    Cross-cutting facts (service wiring, observability contract, Kubernetes translation, CI/CD) are in the
    [master reference](https://github.com/platform-boutique/platform-demo-docs). This site only describes frontend.
