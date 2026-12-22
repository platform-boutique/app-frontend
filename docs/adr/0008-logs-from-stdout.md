# 8. Logs are read from stdout; the OTLP log push can be switched off

Status: accepted (2026-12-22; platform decisions OB-7 and I-23).

## Context

In the cluster a node collector reads the containers' stdout and stderr. The service also pushed every record over OTLP, so each line would be stored twice. Some output was not JSON: with the collector unreachable the OpenTelemetry SDK printed its export errors through Go's standard logger, `net/http` prints a handler panic as multi-line text, and a request error carried its stack trace, newlines included, inside the `error` field. The `request complete` line held the raw request path, so an address typed into a hand-made URL reached the log.

## Decision

- `OTEL_LOGS_EXPORTER=none` stops the OTLP push of the logs. Traces, metrics and profiles are not affected; unset (or `otlp`) pushes as before. Any other value gives a warning and pushes.
- Library output goes through the service's logger: the SDK's error handler and internal logger, and Go's standard `log` package (which `net/http` uses). Errors of the same kind from the SDK are written once a minute; the next one carries `suppressed` with the number held back.
- An uncaught panic in `main` is one JSON line with a `stack` field, then exit code 2. The runtime's dump is no longer printed.
- A panic in a request handler is caught by `recoverPanics` (inside the logging middleware): one JSON line with `error` and `stack`, an answer of `500`, and the server keeps serving. After the answer has begun the connection is cut instead. `http.ErrAbortHandler` passes through.
- A request error logs its message in `error` and, when the error carries one, its stack trace in `stack`.
- The request path in the access line goes through `scrubLogText`, like error texts; the e-mail pattern also finds an address written `%40`.
- The shutdown drain is 25 s (it was 5 s) so a request in flight, at worst an order page of 23 s, is answered before the process ends; the pod needs `terminationGracePeriodSeconds: 36`.

## Consequences

- What the runtime itself writes (fatal errors, `SIGQUIT`/`SIGABRT` dumps) and a panic in a goroutine that a handler starts are still plain text or end the process; the collector has to join them.
- With the push off, a stack without a node collector shows the logs only through `docker logs` / `kubectl logs`.
- Card brand and last four digits that a payment decline carries in its message still appear in the `error` field (only numbers of 13 to 19 digits are masked); that is a separate decision.
- The behaviour of the first three points lives in `internal/obs`, the package every Go service carries.
