{{/*
THE ONE PLACE this chart maps its release-wide values onto a component.

Every component is rendered by service-lib from two dicts and nothing else:
`platform` (what the platform schema describes) and `config` (the component's
own configuration file, exactly as its schema describes it). service-lib
renders `config` verbatim — it adds, drops and renames nothing — so what a
binary reads is what is built here, and the chart's tests validate it with the
schema the binary validates with at start-up.

Why this chart builds `config` at all, when a chart with ONE service hands the
library its own `.Values.config` (docs/guides/charts.md): this is a product
chart. Five components are wired to each other, and what they must agree on
is DERIVED — the stream and subject names from the namespace and the install
name, each caller's account from the release name, the address of `urls`
from its transport mode. A literal in a values file cannot be derived from
the release it is installed into, and agreement by formula is what keeps two
installs from finding each other's stream. The derivation is here, in one
template, and it ends at a dict: nothing below it reads a value.

Returns JSON: {redirect: {platform, config}, urls: ..., web: ..., stat: ...,
log: ...}. Takes the root context.
*/}}
{{- define "url-shortener.components" -}}
{{- $out := dict -}}
{{- range $name := include "url-shortener.componentNames" $ | fromJsonArray -}}
{{- $arg := dict "root" $ "component" $name -}}
{{- $_ := set $out $name (dict "platform" (include "url-shortener.platform" $arg | fromJson) "config" (include "url-shortener.config" $arg | fromJson)) -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
What the platform provides a component. Takes (dict "root" $ "component" <n>).

  - the image is NOT here: service-lib reads this chart's own top-level
    `images.<component>`, the map a release stamps and refuses to publish
    with an empty digest;
  - `drain` is ONE number, used three times: the service's own timeout is
    `config.drain.seconds`, and service-lib derives the grace period and the
    pre-stop delay from it (see service-lib's own comment);
  - `tls.mount` is the release's, not the component's: every workload mounts
    the identity once the transport is on at all, including the ones whose own
    file names no certificate, which is what lets the account that asks for it
    be granted by one RBAC rule for the release. With the transport off no
    workload mounts one, whatever `workloadToken.peerListener` says.
*/}}
{{- define "url-shortener.platform" -}}
{{- $root := .root -}}
{{- $v := $root.Values -}}
{{- $name := .component -}}
{{- $p := dict
  "imagePullPolicy" $v.pullPolicy
  "replicas" (int (include "url-shortener.replicas" (dict "root" $root "component" $name)))
  "resources" (get $v.resources $name)
  "drain" (dict "preStopSeconds" $v.drain.preStopSeconds)
  "podSecurity" $v.podSecurity
  "tls" (dict "csiDriver" $v.tls.csiDriver "mountPath" $v.tls.mountPath "mount" (not (not (include "url-shortener.tlsOn" $root))))
  "telemetry" ($v.otel | default dict)
  "serviceAccount" (dict "name" (include "url-shortener.componentServiceAccountName" .))
-}}
{{- $env := list -}}
{{- $volumes := list -}}
{{- $mounts := list -}}
{{- if or (eq $name "redirect") (eq $name "urls") -}}
{{- /* The two services that own or read the tables: the database client's
environment, its root and its password. `web` holds no database credential —
the ownership rule seen from the consuming side. */ -}}
{{- $env = include "url-shortener.dbEnv" (dict "root" $root "role" $v.database.app "component" $name) | fromYamlArray -}}
{{- /* What `database.maxConnections` was before the connection moved to the
client's environment: this component's share of the server's limit. */ -}}
{{- $env = append $env (dict "name" "CNPG_CLIENT_POOL_MAX" "value" (ternary "10" "20" (eq $name "redirect"))) -}}
{{- $volumes = concat $volumes (include "url-shortener.dbCAVolume" $root | fromYamlArray) (include "url-shortener.dbCredVolume" (dict "root" $root "owner" false "role" $v.database.app) | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.dbCAMount" $root | fromYamlArray) (include "url-shortener.dbCredMount" $root | fromYamlArray) -}}
{{- end -}}
{{- if eq $name "urls" -}}
{{- /* The counters' database: `urls` alone, and only while quota.mode is admin or on. With the mode off (or no `postgres.extraDatabases.atoom`) nothing of the second database is rendered into any pod: no variable, no volume, no mount. A Secret that does not exist yet would block the pod. */ -}}
{{- if include "url-shortener.atoomCounters" $root -}}
{{- $env = concat $env (include "url-shortener.atoomDBEnv" (dict "root" $root "component" $name "owner" false) | fromYamlArray) -}}
{{- $volumes = concat $volumes (include "url-shortener.atoomDBVolumes" (dict "root" $root "owner" false) | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.atoomDBMounts" $root | fromYamlArray) -}}
{{- end -}}
{{- end -}}
{{- if eq $name "redirect" -}}
{{- if include "url-shortener.eventsIdentityOn" $root -}}
{{- $volumes = concat $volumes (include "url-shortener.eventsCAVolume" $root | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.eventsCAMount" $root | fromYamlArray) -}}
{{- else -}}
{{- $volumes = concat $volumes (include "url-shortener.eventsTokenVolume" $root | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.eventsTokenMount" $root | fromYamlArray) -}}
{{- end -}}
{{- end -}}
{{- if and (or (eq $name "redirect") (eq $name "urls")) (include "url-shortener.auditOn" $root) -}}
{{- /* The audit connection's own token: a separate connection from the
events one, whatever authenticates that. */ -}}
{{- $volumes = concat $volumes (include "url-shortener.auditTokenVolume" $root | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.auditTokenMount" $root | fromYamlArray) -}}
{{- end -}}
{{- if or (eq $name "stat") (eq $name "log") -}}
{{- $volumes = concat $volumes (include "url-shortener.eventsTokenVolume" $root | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.eventsTokenMount" $root | fromYamlArray) -}}
{{- end -}}
{{- if eq $name "log" -}}
{{- with $v.archive.bucket.credentialsSecret -}}
{{- /* The NAMES are in the configuration file (`credentialsSecret`); the
values are here, from a Secret, projected as files under `secrets.root`, and
appear in nothing that is rendered, printed or committed. */ -}}
{{- $bucket := $v.archive.bucket -}}
{{- $_ := set $p "secretFiles" (dict "s3/accessKeyID" (dict "secretName" . "key" $bucket.accessKeyIDKey) "s3/secretAccessKey" (dict "secretName" . "key" $bucket.secretAccessKeyKey)) -}}
{{- end -}}
{{- end -}}
{{- if eq $name "stat" -}}
{{- /* The one JVM component. Its embedded web server creates a temporary
directory under java.io.tmpdir (/tmp) at start-up, and service-lib's root file
system is read-only, so without a volume there the process cannot start
("Unable to create tempDir"). The root stays read-only; /tmp is a small
emptyDir, as service-lib's guide says: a process writes to a volume, not
beside itself. The Go and Python components write nothing outside their own
volumes. */ -}}
{{- $volumes = append $volumes (dict "name" "tmp" "emptyDir" (dict "sizeLimit" "64Mi")) -}}
{{- $mounts = append $mounts (dict "name" "tmp" "mountPath" "/tmp") -}}
{{- /* It is also the slow starter: it can take more than 20 s to listen, which
is longer than liveness waits (3 failures, 10 s apart), and a restart in the
middle of starting only starts the wait again. Liveness and readiness do not
run until this check passes; it allows 60 x 2 s = 120 s. */ -}}
{{- $_ := set $p "probes" (dict "startup" (dict "path" "/health/live" "periodSeconds" 2 "failureThreshold" 60)) -}}
{{- end -}}
{{- if or (eq $name "web") (eq $name "stat") -}}
{{- /* The workload token these two send to `urls`: only with an audience named (`<component>.workloadToken.audience`), so without one nothing is added. */ -}}
{{- $volumes = concat $volumes (include "url-shortener.callerTokenVolume" . | fromYamlArray) -}}
{{- $mounts = concat $mounts (include "url-shortener.callerTokenMount" . | fromYamlArray) -}}
{{- end -}}
{{- with (get ($v.jvmOptions | default dict) $name) -}}
{{- $env = append $env (dict "name" "JAVA_TOOL_OPTIONS" "value" .) -}}
{{- end -}}
{{- if $env -}}{{- $_ := set $p "env" $env -}}{{- end -}}
{{- if $volumes -}}{{- $_ := set $p "volumes" $volumes -}}{{- end -}}
{{- if $mounts -}}{{- $_ := set $p "volumeMounts" $mounts -}}{{- end -}}
{{- toJson $p -}}
{{- end -}}

{{/*
The `tls` block of a component that SERVES an authenticated boundary: `urls`
and `redirect`. Takes (dict "root" $ "component" <n> "peers" <list>); returns
JSON, `null` while the transport is off for that component.

toJson rather than text, so an EMPTY allow-list is `[]` and never a key with
nothing under it. The second is YAML null, the service refuses it at start-up
("tls.peers: got null, want array"), and the pod crash-loops — and the state
that triggers it is the DEFAULT, because an empty allow-list is what a
service nobody has been granted looks like.
*/}}
{{- define "url-shortener.servingTLS" -}}
{{- $v := .root.Values -}}
{{- $mode := include "url-shortener.tlsMode" (dict "root" .root "component" .component) -}}
{{- if ne $mode "off" -}}
{{- $tls := dict
  "mode" $mode
  "certFile" (printf "%s/tls.crt" $v.tls.mountPath)
  "keyFile" (printf "%s/tls.key" $v.tls.mountPath)
  "caFile" (printf "%s/ca.crt" $v.tls.mountPath)
  "trustDomain" (required "tls.trustDomain is required once tls.mode is not off: without it a peer from any trust domain is admitted" $v.tls.trustDomain)
  "peers" .peers
-}}
{{- if eq $mode "permissive" -}}
{{- $_ := set $tls "address" (printf ":%v" $v.tls.port) -}}
{{- end -}}
{{- toJson $tls -}}
{{- else -}}
null
{{- end -}}
{{- end -}}

{{/*
The `tls` block of a component that only CALLS the URL service (`web`,
`stat`): `strict` whenever the transport is on at all, including while the rest
of the release is `permissive` — and that is not a copy-paste slip.

These SERVE nothing on the boundary. For a component that only calls out there
is no third state: it either presents an identity or it does not, and
`permissive` is meaningless because there is no second listener to put
anywhere. Rendering it produced a crash loop with an error about a listener
address on a component that has none. `permissive` exists so an edge can
migrate one CALLER at a time, and this chart wires both ends of this call.

`peers` is who this component will ACCEPT AN ANSWER FROM, which is NOT the
same question as who may call the URL service and must not share a list with
it: one is "may this caller in", the other is "is the thing that answered the
service I meant to reach". It is the URL service's OWN account.

Nothing at all once they dial the peer listener
(`workloadToken.peerListener.mode: call`): that one speaks plain HTTP, and the
token is what they show.
*/}}
{{- define "url-shortener.clientTLS" -}}
{{- $v := .Values -}}
{{- if and (include "url-shortener.urlsClientTLSOn" .) (not (include "url-shortener.callsPeerListener" .)) -}}
{{- toJson (dict
  "mode" "strict"
  "certFile" (printf "%s/tls.crt" $v.tls.mountPath)
  "keyFile" (printf "%s/tls.key" $v.tls.mountPath)
  "caFile" (printf "%s/ca.crt" $v.tls.mountPath)
  "trustDomain" (required "tls.trustDomain is required once tls.mode is not off: without it a peer from any trust domain is admitted" $v.tls.trustDomain)
  "peers" (list (dict "namespace" .Release.Namespace "serviceAccount" (include "url-shortener.componentServiceAccountName" (dict "root" . "component" "urls"))))
) -}}
{{- else -}}
null
{{- end -}}
{{- end -}}

{{/*
Where the URL service is, for the two components that call it. Which PORT
depends on its mode, because that is what decides where its authenticated
listener is: under `strict` it is the ordinary port speaking TLS, and under
`permissive` it is a second one beside the cleartext original. The peer
listener, once they are told to call it, comes before both.
*/}}
{{- define "url-shortener.urlsAddress" -}}
{{- $mode := include "url-shortener.tlsMode" (dict "root" . "component" "urls") -}}
{{- if include "url-shortener.callsPeerListener" . -}}
{{ include "url-shortener.peerListenerAddress" (dict "root" . "component" "urls") }}
{{- else if eq $mode "strict" -}}
https://{{ include "url-shortener.name" . }}-urls:8080
{{- else if eq $mode "permissive" -}}
https://{{ include "url-shortener.name" . }}-urls:{{ .Values.tls.port }}
{{- else -}}
http://{{ include "url-shortener.name" . }}-urls:8080
{{- end -}}
{{- end -}}

{{/*
The broker, as a component reads it. The broker authenticates its clients, or
it does not; a token is a projected ServiceAccount token this pod cannot
forge. `identity` is redirect alone: its certificate is the credential, with
no token file, so a certificate the broker cannot map is refused instead of
falling through to the token path.
*/}}
{{- define "url-shortener.natsConfig" -}}
{{- $v := .root.Values -}}
{{- $nats := dict "url" $v.events.url -}}
{{- $identity := "" -}}
{{- if .identity -}}{{- $identity = include "url-shortener.eventsIdentityOn" .root -}}{{- end -}}
{{- if $identity -}}
{{- $tls := dict "caFile" (printf "/var/run/events-ca/%s" $v.events.tls.caKey) -}}
{{- with $v.events.tls.serverName -}}{{- $_ := set $tls "serverName" . -}}{{- end -}}
{{- $_ := set $nats "tls" $tls -}}
{{- else -}}
{{- with $v.events.auth.audience -}}{{- $_ := set $nats "tokenFile" "/var/run/events/token" -}}{{- end -}}
{{- end -}}
{{- toJson $nats -}}
{{- end -}}

{{/*
A component's configuration file, as a dict, for the schema the binary
validates against (schemas/*.json). Takes (dict "root" $ "component" <n>);
returns JSON. Only what the binary's schema names is here: no secret, and no
database either — the connection is the libpq environment (platform.env) and
the password is a mounted file the client re-reads.
*/}}
{{- define "url-shortener.config" -}}
{{- $root := .root -}}
{{- $v := $root.Values -}}
{{- $name := .component -}}
{{- $cfg := dict
  "probes" (dict "address" ":7070")
  "log" (dict "level" $v.log.level)
  "drain" (dict "seconds" $v.drain.seconds)
-}}
{{- if or (eq $name "redirect") (eq $name "urls") (eq $name "web") -}}
{{- $_ := set $cfg "listen" (dict "address" ":8080") -}}
{{- end -}}
{{- if eq $name "redirect" -}}
{{- $tls := include "url-shortener.servingTLS" (dict "root" $root "component" "redirect" "peers" ($v.tls.peers.redirect | default list)) | fromJson -}}
{{- if $tls -}}{{- $_ := set $cfg "tls" $tls -}}{{- end -}}
{{- $wt := include "url-shortener.workloadToken" (dict "root" $root "component" "redirect") | fromJson -}}
{{- if $wt -}}{{- $_ := set $cfg "workloadToken" $wt -}}{{- end -}}
{{- $_ := set $cfg "events" (dict
  "nats" (include "url-shortener.natsConfig" (dict "root" $root "identity" true) | fromJson)
  "redirectSubject" (include "url-shortener.redirectSubject" $root)
  "requestSubject" (include "url-shortener.requestSubject" $root)) -}}
{{- with include "url-shortener.auditConfig" $root | fromJson -}}{{- $_ := set $cfg "audit" . -}}{{- end -}}
{{- else if eq $name "urls" -}}
{{- /*
This release's OWN callers first, and then whoever the operator added.

The chart knows its internal callers — it is the thing that wired them to this
service — so it grants them, and `tls.peers.urls` is for callers OUTSIDE the
release. Leaving the internal ones to the operator would mean a chart whose
default configuration cannot talk to itself: every install of `strict` comes up
with the counter refused at the handshake, and the error names a certificate
rather than a list nobody filled in. They are exactly `web` and `stat`, each as
its own account; `redirect` and `log` never call it, so they are not admitted.
*/ -}}
{{- $peers := list -}}
{{- range (list "web" "stat") -}}
{{- $peers = append $peers (dict "namespace" $root.Release.Namespace "serviceAccount" (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" .))) -}}
{{- end -}}
{{- $peers = concat $peers ($v.tls.peers.urls | default list) -}}
{{- $tls := include "url-shortener.servingTLS" (dict "root" $root "component" "urls" "peers" $peers) | fromJson -}}
{{- $limits := dict -}}
{{- if $tls -}}
{{- $_ := set $cfg "tls" $tls -}}
{{- /* LimitsService, which changes how many links a customer may create, is
narrower than the listener: `tls.peers` above admits `stat` and whoever an
operator added, and none of them may call it. Only this release's own `web` is
granted, by its account, and it is not configurable: an operator who adds a
caller to `tls.peers.urls` does not thereby let it set a limit. With the
transport off there is no certificate to match, so nothing is rendered and the
service refuses every call that has no workload token to go by. The web account
must be the web's alone (see checkWebAccountForLimits): the grant is the
account, not the component. */ -}}
{{- include "url-shortener.checkWebAccountForLimits" $root -}}
{{- $_ := set $limits "peers" (list (dict "namespace" $root.Release.Namespace "serviceAccount" (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" "web")))) -}}
{{- end -}}
{{- /* The same one account on the peer listener, as its token names it: the issuer of this release's cluster and the web's subject. */ -}}
{{- if include "url-shortener.peerListener" $root -}}
{{- $_ := set $limits "callers" (list (include "url-shortener.ownCaller" (dict "root" $root "account" (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" "web"))) | fromJson)) -}}
{{- end -}}
{{- if $limits -}}{{- $_ := set $cfg "limits" $limits -}}{{- end -}}
{{- /* Workload tokens on the peer listener: no key at all while the mode is off. */ -}}
{{- $wt := include "url-shortener.workloadToken" (dict "root" $root "component" "urls") | fromJson -}}
{{- if $wt -}}{{- $_ := set $cfg "workloadToken" $wt -}}{{- end -}}
{{- /* Admission of link creation (truvity/quota). Rendered ONLY when the mode is admin or on: an off release has no `quota` key at all, which is what the binary reads as off. The values schema refuses any other mode. */ -}}
{{- with $v.quota -}}
{{- if and .mode (ne .mode "off") -}}
{{- $q := dict "mode" .mode -}}
{{- with .customer -}}{{- $_ := set $q "customer" . -}}{{- end -}}
{{- /* The release's own prober is not counted, so a mode that counts tells `urls` which account that is, exactly as audit's block does, and refuses a release whose prober it could not tell apart. */ -}}
{{- if and (eq .mode "on") $root.Values.prober.enabled -}}
{{- if and (not (include "url-shortener.callsPeerListener" $root)) (eq (include "url-shortener.tlsMode" (dict "root" $root "component" "urls")) "off") -}}
{{- fail "quota.mode on with prober.enabled needs the transport on for urls (tls.mode permissive or strict): the prober is not counted, and without an identity its calls cannot be told apart. Turn the prober off, or set quota.mode to admin or off" -}}
{{- end -}}
{{- range $key, $identity := include "url-shortener.proberIdentity" $root | fromJson -}}{{- $_ := set $q $key $identity -}}{{- end -}}
{{- end -}}
{{- $_ := set $cfg "quota" $q -}}
{{- end -}}
{{- end -}}
{{- with include "url-shortener.auditConfig" $root | fromJson -}}{{- $_ := set $cfg "audit" . -}}{{- end -}}
{{- else if eq $name "stat" -}}
{{- $tls := include "url-shortener.clientTLS" $root | fromJson -}}
{{- if $tls -}}{{- $_ := set $cfg "tls" $tls -}}{{- end -}}
{{- $_ := set $cfg "urls" (dict "address" (include "url-shortener.urlsAddress" $root)) -}}
{{- with include "url-shortener.callerTokenConfig" (dict "root" $root "component" "stat") | fromJson -}}{{- $_ := set $cfg "workloadToken" . -}}{{- end -}}
{{- $_ := set $cfg "events" (dict
  "nats" (include "url-shortener.natsConfig" (dict "root" $root "identity" false) | fromJson)
  "consumer" (dict "stream" (include "url-shortener.eventsStream" $root) "durable" (include "url-shortener.statConsumer" $root) "subject" (include "url-shortener.redirectSubject" $root))) -}}
{{- else if eq $name "web" -}}
{{- with $v.web.csp -}}
{{- $csp := dict "mode" (.mode | default "report-only") "connectSrc" (.connectSrc | default list) -}}
{{- with .reportUri -}}{{- $_ := set $csp "reportUri" . -}}{{- end -}}
{{- $_ := set $cfg "csp" $csp -}}
{{- end -}}
{{- with $v.web.faro -}}
{{- if .enabled -}}
{{- $faro := dict "enabled" true "collectorUrl" (.collectorUrl | default "/faro/collect") "appName" (.appName | default "url-shortener-web") "sampleRate" (.sampleRate | default 1) -}}
{{- with .apiKey -}}{{- $_ := set $faro "apiKey" . -}}{{- end -}}
{{- with .environment -}}{{- $_ := set $faro "environment" . -}}{{- end -}}
{{- $_ := set $cfg "faro" $faro -}}
{{- end -}}
{{- end -}}
{{- /* Who is signed in and the sign-out link: rendered only when both paths are given, so the default render has no `account` key. One without the other is a mistake, not a half feature. */ -}}
{{- with $v.web.account -}}
{{- if or .whoamiPath .signOutPath -}}
{{- if not (and .whoamiPath .signOutPath) -}}
{{- fail "web.account.whoamiPath and web.account.signOutPath go together: set both or neither" -}}
{{- end -}}
{{- $_ := set $cfg "account" (dict "whoamiPath" .whoamiPath "signOutPath" .signOutPath) -}}
{{- end -}}
{{- end -}}
{{- /* The admin endpoints: rendered only when switched on, so the default render has no `admin` key and the front end reads that as off. */ -}}
{{- with $v.web.admin -}}
{{- if .enabled -}}{{- $_ := set $cfg "admin" (dict "enabled" true) -}}{{- end -}}
{{- end -}}
{{- $tls := include "url-shortener.clientTLS" $root | fromJson -}}
{{- if $tls -}}{{- $_ := set $cfg "tls" $tls -}}{{- end -}}
{{- $_ := set $cfg "urls" (dict "address" (include "url-shortener.urlsAddress" $root)) -}}
{{- with include "url-shortener.callerTokenConfig" (dict "root" $root "component" "web") | fromJson -}}{{- $_ := set $cfg "workloadToken" . -}}{{- end -}}
{{- $_ := set $cfg "assets" (dict "directory" "/app/assets") -}}
{{- else if eq $name "log" -}}
{{- $bucket := $v.archive.bucket -}}
{{- $b := dict "name" (required "archive.bucket.name is required: a component that archives to a bucket nobody named has nowhere to write" $bucket.name) -}}
{{- with $bucket.region -}}{{- $_ := set $b "region" . -}}{{- end -}}
{{- with $bucket.endpoint -}}{{- $_ := set $b "endpoint" . -}}{{- end -}}
{{- with $bucket.ca -}}{{- $_ := set $b "ca" . -}}{{- end -}}
{{- if $bucket.pathStyle -}}{{- $_ := set $b "pathStyle" true -}}{{- end -}}
{{- if $bucket.credentialsSecret -}}
{{- $_ := set $b "credentialsSecret" (dict "accessKeyID" "s3/accessKeyID" "secretAccessKey" "s3/secretAccessKey") -}}
{{- $_ := set $cfg "secrets" (dict "source" "file" "root" "/var/run/secrets/log") -}}
{{- end -}}
{{- $_ := set $cfg "events" (dict
  "nats" (include "url-shortener.natsConfig" (dict "root" $root "identity" false) | fromJson)
  "consumer" (dict "stream" (include "url-shortener.eventsStream" $root) "durable" (include "url-shortener.logConsumer" $root) "subject" (include "url-shortener.requestSubject" $root))) -}}
{{- $_ := set $cfg "archive" (dict "bucket" $b "prefix" $v.archive.prefix "batch" (dict "maxRecords" $v.archive.batch.maxRecords "maxSeconds" $v.archive.batch.maxSeconds)) -}}
{{- end -}}
{{- toJson $cfg -}}
{{- end -}}
