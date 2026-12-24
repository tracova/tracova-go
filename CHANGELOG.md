# Changelog

Versions follow [Semantic Versioning](https://semver.org). Below 1.0, a minor version may change the API; it is then listed under **Changed**.

## 0.1.0 (2026-12-24)

The first version.

- Errors with their chain and stack, panics, messages, breadcrumbs, users, tags, contexts and attachments
- Middleware for `net/http` and Gin (`tracova-go/gin`)
- `slog` handler: errors as events, other lines as breadcrumbs, and optionally all lines in the log explorer
- Traces across services, with spans for outgoing requests and `database/sql` queries (`tracova-go/sql`)
- Metrics, runtime metrics and CPU profiles
- Release health, a health handler and heartbeats
