<!-- Generated from the chart's values contract. Do not edit. -->

## Values

| Key | Type | Default | Description |
|---|---|---|---|
| `service-lib.global` | OpenObject |  | Helm's own `global` block, passed through unchanged. |
| `installName` | string | `""` | The name this install is known by, folded into the NATS subject and durable consumer names. Empty means this chart's own release name. Letters, digits and hyphens only, at most 40 characters. |
| `tier` | Tier | `"test"` | Which kind of install this is, as url-shortener-infra's `tier`. `primary`: the identity ServiceAccount is rendered by url-shortener-infra, not here. `test`: this chart renders every account. |
| `availability` | "single" \| "high" | `"single"` | How much redundancy this cluster wants (delivery interface step 14). `single`: one replica of every component and no PodDisruptionBudget. `high`: two replicas of every component and a PodDisruptionBudget for each component that runs two or more. Absent means `single`. |
| `alerts.enabled` | boolean | `false` |  |
| `alerts.ruleLabels` | map of string | `{}` |  |
| `alerts.alertLabels` | map of NonEmptyString | `{}` |  |
| `alerts.interval` | PromDuration |  |  |
| `alerts.remote.enabled` | boolean | `false` |  |
| `alerts.remote.clusterName` | DnsLabel |  |  |
| `alerts.remote.namespace` | DnsLabel |  |  |
| `alerts.prober.namespace` | DnsLabel |  |  |
| `alerts.journeyFailing.enabled` | boolean | `true` |  |
| `alerts.journeyFailing.for` | PromDuration | `"10m"` |  |
| `alerts.journeyFailing.ratio` | number | `0.5` |  |
| `alerts.journeyFailing.window` | PromDuration | `"15m"` |  |
| `alerts.proberAbsent.enabled` | boolean | `true` |  |
| `alerts.proberAbsent.for` | PromDuration | `"15m"` |  |
| `alerts.urlsRpcLatency.enabled` | boolean | `true` |  |
| `alerts.urlsRpcLatency.for` | PromDuration | `"15m"` |  |
| `alerts.urlsRpcLatency.seconds` | number | `1` |  |
| `alerts.urlsRpcErrors.enabled` | boolean | `true` |  |
| `alerts.urlsRpcErrors.for` | PromDuration | `"10m"` |  |
| `alerts.urlsRpcErrors.ratio` | number | `0.05` |  |
| `alerts.urlsRpcErrors.minCallsPerSecond` | number | `0.05` |  |
| `alerts.urlsRpcErrors.codes` | StatusCodeList | `"INTERNAL\|UNKNOWN\|UNAVAILABLE\|DATA_LOSS\|DEADLINE_EXCEEDED"` |  |
| `alerts.redirectHttp5xx.enabled` | boolean | `true` |  |
| `alerts.redirectHttp5xx.for` | PromDuration | `"10m"` |  |
| `alerts.redirectHttp5xx.ratio` | number | `0.05` |  |
| `alerts.redirectHttp5xx.minRequestsPerSecond` | number | `0.05` |  |
| `alerts.webHttp5xx.enabled` | boolean | `true` |  |
| `alerts.webHttp5xx.for` | PromDuration | `"10m"` |  |
| `alerts.webHttp5xx.ratio` | number | `0.05` |  |
| `alerts.webHttp5xx.minRequestsPerSecond` | number | `0.05` |  |
| `alerts.redirectLatency.enabled` | boolean | `true` |  |
| `alerts.redirectLatency.for` | PromDuration | `"15m"` |  |
| `alerts.redirectLatency.seconds` | number | `0.5` |  |
| `alerts.webLatency.enabled` | boolean | `true` |  |
| `alerts.webLatency.for` | PromDuration | `"15m"` |  |
| `alerts.webLatency.seconds` | number | `2` |  |
| `database.host` | NonEmptyString |  | The database host. Every install names its own. |
| `database.name` | NonEmptyString | `"url_shortener"` |  |
| `database.clusterDomain` | NonEmptyString | `"cluster.local"` |  |
| `database.tls.mode` | "verify-full" | `"verify-full"` | Only verify-full: the database client verifies the server against the root below, or does not connect. Kept so a platform that already sets it keeps rendering; `require` is refused. |
| `database.tls.rootCA.configMapName` | string | `""` | The ConfigMap holding the root the database server certificate chains to. Required. |
| `database.tls.rootCA.key` | NonEmptyString | `"ca-certificates.crt"` |  |
| `database.migration.role` | NonEmptyString | `"url_shortener_owner"` |  |
| `database.migration.passwordSecret` | NonEmptyString |  | The Secret holding the role's password. Every install names its own. |
| `database.migration.passwordKey` | NonEmptyString | `"password"` |  |
| `database.owner.role` | NonEmptyString |  |  |
| `database.owner.passwordSecret` | NonEmptyString |  |  |
| `database.owner.passwordKey` | NonEmptyString |  |  |
| `database.app.role` | NonEmptyString | `"url_shortener_app"` |  |
| `database.app.passwordSecret` | NonEmptyString |  | The Secret holding the role's password. Every install names its own. |
| `database.app.passwordKey` | NonEmptyString | `"password"` |  |
| `events.url` | NonEmptyString |  | The events server's URL. Every install names its own. |
| `events.auth.audience` | string | `""` |  |
| `events.auth.expirationSeconds` | PositiveInt | `3600` |  |
| `events.tls.enabled` | boolean | `false` |  |
| `events.tls.serverName` | string | `""` |  |
| `events.tls.caConfigMap` | string | `""` |  |
| `events.tls.caKey` | NonEmptyString | `"ca-certificates.crt"` |  |
| `archive.bucket.name` | NonEmptyString |  | The bucket, which exists already. Every install names its own. |
| `archive.bucket.region` | string | `""` |  |
| `archive.bucket.endpoint` | string | `""` |  |
| `archive.bucket.ca` | string | `""` |  |
| `archive.bucket.pathStyle` | boolean | `false` |  |
| `archive.bucket.credentialsSecret` | string | `""` | The Secret holding static credentials. Empty means the SDK's ambient credentials, which is what a workload identity provides. |
| `archive.bucket.accessKeyIDKey` | NonEmptyString | `"accessKeyID"` |  |
| `archive.bucket.secretAccessKeyKey` | NonEmptyString | `"secretAccessKey"` |  |
| `archive.prefix` | NonEmptyString | `"url-shortener/requests"` |  |
| `archive.batch.maxRecords` | PositiveInt | `500` |  |
| `archive.batch.maxSeconds` | PositiveInt | `60` |  |
| `log.level` | LogLevel | `"info"` |  |
| `replicas.redirect` | NonNegativeInt |  |  |
| `replicas.stat` | NonNegativeInt |  |  |
| `replicas.log` | NonNegativeInt |  |  |
| `replicas.urls` | NonNegativeInt |  |  |
| `replicas.web` | NonNegativeInt |  |  |
| `resources.redirect` | OpenObject | `{"requests": {"cpu": "50m", "memory": "64Mi"}}` |  |
| `resources.stat` | OpenObject | `{"requests": {"cpu": "50m", "memory": "64Mi"}}` |  |
| `resources.migrate` | OpenObject | `{"requests": {"cpu": "50m", "memory": "64Mi"}}` |  |
| `resources.log` | OpenObject | `{"requests": {"cpu": "50m", "memory": "128Mi"}}` |  |
| `resources.urls` | OpenObject | `{"requests": {"cpu": "50m", "memory": "64Mi"}}` |  |
| `resources.web` | OpenObject | `{"requests": {"cpu": "50m", "memory": "96Mi"}}` |  |
| `resources.verify` | OpenObject | `{"requests": {"cpu": "50m", "memory": "64Mi"}}` |  |
| `route.enabled` | boolean | `false` |  |
| `route.hostname` | string | `""` |  |
| `route.parentRef.name` | string | `""` |  |
| `route.parentRef.namespace` | string | `""` |  |
| `route.parentRef.sectionName` | string | `""` |  |
| `route.parentRef.group` | string | `""` |  |
| `route.parentRef.kind` | string | `""` |  |
| `route.ruleName` | NonEmptyString | `"app"` |  |
| `route.faro.enabled` | boolean | `false` |  |
| `route.faro.ruleName` | NonEmptyString | `"faro"` |  |
| `route.faro.path` | UrlPath | `"/faro/collect"` |  |
| `route.faro.rewritePath` | UrlPathOrEmpty | `""` |  |
| `route.faro.requestBufferLimit` | BufferLimit |  | The largest request body the gateway accepts on the telemetry rule, as a quantity such as 256Ki. Absent renders no policy. |
| `route.faro.backend.name` | string | `""` |  |
| `route.faro.backend.namespace` | string | `""` |  |
| `route.faro.backend.port` | NonNegativeInt | `0` |  |
| `route.redirectRuleName` | NonEmptyString | `"redirect"` | The rule that resolves short links. Separate from ruleName so a policy can protect the site without locking the public resolver. |
| `serviceAccount.create` | boolean | `true` |  |
| `serviceAccount.app.name` | string | `""` |  |
| `serviceAccount.app.annotations` | map of string | `{}` |  |
| `serviceAccount.migrate.name` | string | `""` |  |
| `serviceAccount.migrate.annotations` | map of string | `{}` |  |
| `serviceAccount.components.redirect.name` | DnsName |  |  |
| `serviceAccount.components.redirect.annotations` | map of string |  |  |
| `serviceAccount.components.urls.name` | DnsName |  |  |
| `serviceAccount.components.urls.annotations` | map of string |  |  |
| `serviceAccount.components.web.name` | DnsName |  |  |
| `serviceAccount.components.web.annotations` | map of string |  |  |
| `serviceAccount.components.stat.name` | DnsName |  |  |
| `serviceAccount.components.stat.annotations` | map of string |  |  |
| `serviceAccount.components.log.name` | DnsName |  |  |
| `serviceAccount.components.log.annotations` | map of string |  |  |
| `web.csp.mode` | CspMode | `"report-only"` |  |
| `web.csp.connectSrc` | list of HttpOrigin | `[]` |  |
| `web.csp.reportUri` | ReportUri | `""` |  |
| `web.account.whoamiPath` | string | `""` |  |
| `web.account.signOutPath` | string | `""` |  |
| `web.faro.enabled` | boolean | `false` |  |
| `web.faro.collectorUrl` | CollectorUrl | `"/faro/collect"` |  |
| `web.faro.apiKey` | PublicKey | `""` |  |
| `web.faro.appName` | string | `"url-shortener-web"` |  |
| `web.faro.environment` | string | `""` |  |
| `web.faro.sampleRate` | Ratio | `1` |  |
| `drain.seconds` | PositiveInt | `20` |  |
| `drain.preStopSeconds` | NonNegativeInt | `5` |  |
| `identityCheck.expectAccount` | string | `""` | The AWS account (12 digits) the identity check requires the pod to run in. Empty checks nothing about the account. Needs an identity-check image from truvity/k8s v0.34.0 or later. |
| `disruption.enabled` | boolean |  | Absent follows `availability`: a budget renders for `high` only. |
| `disruption.maxUnavailable` | NonNegativeInt | `1` |  |
| `tls.mode` | TlsMode | `"off"` | The release-wide default for the components that serve an authenticated boundary. `strict` is accepted here only where `redirect` is overridden below: redirect is gateway-fronted and can never be strict, so the render refuses it when inherited. To make only the URL service strict, set `permissive` (or `off`) here and `tls.components.urls.mode: strict`. |
| `tls.components.urls.mode` | TlsMode |  |  |
| `tls.components.redirect.mode` | GatewayTlsMode |  |  |
| `tls.trustDomain` | string | `""` |  |
| `tls.csiDriver` | NonEmptyString | `"spiffe.csi.cert-manager.io"` |  |
| `tls.mountPath` | NonEmptyString | `"/var/run/identity"` |  |
| `tls.grantRequest` | boolean | `true` |  |
| `tls.port` | Port | `8443` |  |
| `tls.peers.redirect` | list of UrlShortenerTlsPeersRedirectItem | `[]` |  |
| `tls.peers.urls` | list of UrlShortenerTlsPeersRedirectItem | `[]` |  |
| `podSecurity.runAsUser` | NonNegativeInt | `65532` |  |
| `podSecurity.runAsGroup` | NonNegativeInt | `65532` |  |
| `podSecurity.fsGroup` | NonNegativeInt | `65532` |  |
| `audit.enabled` | boolean | `false` |  |
| `audit.customer` | string | `""` | customer_id of every usage event: who pays for the use. 1 to 128 characters of A-Z a-z 0-9 . _ : + = @ ~ * -, no '/', not an e-mail address. Required when enabled. |
| `audit.scope` | string | `""` | metadata.log_name of every record: the scope of the audit writer's AuditLog. Required when enabled. |
| `audit.stream` | NonEmptyString | `"url-shortener-audit"` |  |
| `audit.subject` | NonEmptyString | `"url-shortener.audit.url-shortener"` |  |
| `audit.nats.url` | string | `""` | Empty is events.url. |
| `audit.nats.audience` | string | `""` | Empty is events.auth.audience. |
| `audit.nats.expirationSeconds` | PositiveInt | `3600` |  |
| `audit.sample.schedule` | NonEmptyString | `"5 * * * *"` |  |
| `audit.sample.resources` | OpenObject | `{"requests": {"cpu": "10m", "memory": "32Mi"}, "limits": {"memory": "128Mi"}}` | Passed to Kubernetes verbatim. |
| `prober.enabled` | boolean | `false` |  |
| `prober.interval` | NonEmptyString | `"10s"` |  |
| `prober.keyPrefix` | NonEmptyString | `"probe-"` |  |
| `prober.statSettle` | string | `"60s"` |  |
| `prober.resources` | OpenObject | `{"requests": {"cpu": "10m", "memory": "32Mi"}}` | Passed to Kubernetes verbatim, so the inside stays open: the platform validates it, and a chart that reimplements that schema goes stale. |
| `prober.log.level` | LogLevel | `"info"` |  |
| `prober.drain.seconds` | PositiveInt | `5` |  |
| `prober.serviceAccount.create` | boolean | `true` |  |
| `prober.serviceAccount.name` | string | `""` |  |
| `images.migrate.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.migrate.repository` | NonEmptyString | `"truvity/url-shortener/migrate"` |  |
| `images.migrate.tag` | string | `""` |  |
| `images.migrate.digest` | string | `""` |  |
| `images.redirect.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.redirect.repository` | NonEmptyString | `"truvity/url-shortener/redirect"` |  |
| `images.redirect.tag` | string | `""` |  |
| `images.redirect.digest` | string | `""` |  |
| `images.urls.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.urls.repository` | NonEmptyString | `"truvity/url-shortener/urls"` |  |
| `images.urls.tag` | string | `""` |  |
| `images.urls.digest` | string | `""` |  |
| `images.stat.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.stat.repository` | NonEmptyString | `"truvity/url-shortener/stat"` |  |
| `images.stat.tag` | string | `""` |  |
| `images.stat.digest` | string | `""` |  |
| `images.log.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.log.repository` | NonEmptyString | `"truvity/url-shortener/log"` |  |
| `images.log.tag` | string | `""` |  |
| `images.log.digest` | string | `""` |  |
| `images.web.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.web.repository` | NonEmptyString | `"truvity/url-shortener/web"` |  |
| `images.web.tag` | string | `""` |  |
| `images.web.digest` | string | `""` |  |
| `images.prober.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.prober.repository` | NonEmptyString | `"truvity/url-shortener/prober"` |  |
| `images.prober.tag` | string | `""` |  |
| `images.prober.digest` | string | `""` |  |
| `images.identity-check.registry` | NonEmptyString | `"ghcr.io"` |  |
| `images.identity-check.repository` | NonEmptyString | `"truvity/k8s/identity-check"` |  |
| `images.identity-check.tag` | string | `"0.34.0"` |  |
| `images.identity-check.digest` | string | `"sha256:9fc40a066f5455eb807f0826f7083b0ead46924956af3c8ed5e2c381233d1a38"` |  |
| `pullPolicy` | PullPolicy | `"IfNotPresent"` |  |
| `otel.endpoint` | string | `""` |  |
| `otel.protocol` | OtelProtocol | `"http/protobuf"` |  |
| `otel.tracesSampler` | NonEmptyString | `"parentbased_traceidratio"` |  |
| `otel.sampleRatio` | NonEmptyString | `"0.1"` |  |
| `otel.resourceAttributes` | map of string | `{}` |  |
