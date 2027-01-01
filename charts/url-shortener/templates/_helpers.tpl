{{/*
The install's name, which every object here is prefixed with. Two installs
in one namespace must not collide, and a name derived from the release is
the only thing that guarantees it.
*/}}
{{- define "url-shortener.name" -}}
{{- .Release.Name -}}
{{- end -}}

{{/*
app.kubernetes.io/version is this chart's OWN version — never a value,
because the charts release under one version together (see
.github/workflows/release.yaml's own comment on why url-shortener and
url-shortener-infra ship as one) and a value could
disagree with what the release actually stamped. Quoted: an appVersion
that happens to look like a number (e.g. a bare "2") must still render as
a label VALUE, not a YAML integer metadata.labels rejects.

Never in a Deployment's own selector — see
service-lib's selectorLabels and
templates/poddisruptionbudget.yaml, which build their selectors from
name/instance/component alone: a selector that included this would stop
matching the incumbent replicas the moment a rollout changed it, which is
the opposite of what a rolling update needs.

This is also the ONE label a verification reads off a live pod to prove it
is judging the version that was actually promoted.
*/}}
{{- define "url-shortener.labels" -}}
app.kubernetes.io/name: url-shortener
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end -}}

{{/*
The database connection, as the libpq environment the platform's PostgreSQL
client library reads (the same names the database chart's `cnpg-client.env`
helper renders): host, port, database, role, and the CA file. Nothing here is a connection URL. A URL is a string a parameter can
be dropped from on its way to the driver, and a dropped `sslrootcert` turns
verify-full into a connection that does not verify; the client takes parts and
refuses anything weaker than verify-full.

That helper is not included itself: it mounts a CLIENT CERTIFICATE from a
Secret named for the cluster, and this chart's roles log in with a password
against a root the platform hands in as a ConfigMap. The names are the same;
the sources differ.

Takes (dict "root" $ "role" <.Values.database.owner|app> "component" <name>).
The password is a FILE, not a variable: the client re-reads it for every new
connection, so a rotated Secret reaches a running pod within one connection
lifetime without a restart. See dbPasswordVolume.
*/}}
{{- define "url-shortener.dbEnv" -}}
{{- $root := .root -}}
{{- if include "url-shortener.pgShared" $root -}}
- name: PGHOST
  value: {{ $root.Values.postgres.host | quote }}
- name: PGPORT
  value: "5432"
- name: PGDATABASE
  value: {{ $root.Values.postgres.database | quote }}
- name: PGUSER
  value: {{ include "url-shortener.pgSharedRole" (dict "root" $root "owner" (eq .component "migrate")) | quote }}
- name: PGSSLMODE
  value: verify-full
- name: PGSSLROOTCERT
  value: {{ include "url-shortener.dbCAMountPath" $root }}/ca.crt
- name: PGSSLCERT
  value: {{ include "url-shortener.dbClientMountPath" $root }}/tls.crt
- name: PGSSLKEY
  value: {{ include "url-shortener.dbClientMountPath" $root }}/tls.key
{{- else -}}
- name: PGHOST
  value: {{ include "url-shortener.dbHost" $root | quote }}
- name: PGPORT
  value: "5432"
- name: PGDATABASE
  value: {{ $root.Values.database.name | quote }}
- name: PGUSER
  value: {{ .role.role | quote }}
- name: PGSSLMODE
  value: verify-full
- name: PGSSLROOTCERT
  value: {{ include "url-shortener.dbCAMountPath" $root }}/{{ $root.Values.database.tls.rootCA.key | default "ca-certificates.crt" }}
- name: CNPG_CLIENT_PASSWORD_FILE
  value: {{ include "url-shortener.dbPasswordMountPath" $root }}/password
{{- end }}
- name: PGAPPNAME
  value: {{ printf "%s-%s" (include "url-shortener.name" $root) .component | quote }}
{{- end -}}

{{/*
pgShared is non-empty when the release's database sits in its namespace's
shared cluster (truvity/arch D-1680): the platform hands the explicit
interface postgres.{host, database, ownerSecret, appSecret, serverCASecret}
(arch D-1795) of its database release (cnpg-database, arch D-1793), which
owns the database and its roles (arch SEC-67). The services then sign in as
<database>_app and the migration as <database>_owner, each with its role's
client certificate and no password, and verify the server against
<serverCASecret> key ca.crt. Every database.* connection key is then not read.
*/}}
{{- define "url-shortener.pgShared" -}}
{{- dig "host" "" (.Values.postgres | default dict) -}}
{{- end -}}

{{/*
pgSharedRole: <database>_owner for the migration, <database>_app for the
services (cnpg-database's slot names). Takes (dict "root" $ "owner" bool).
*/}}
{{- define "url-shortener.pgSharedRole" -}}
{{- $db := required "postgres.database is the database of the release on the shared cluster" .root.Values.postgres.database -}}
{{- printf "%s_%s" $db (ternary "owner" "app" (eq .owner true)) -}}
{{- end -}}

{{/*
pgSharedClientSecret: the client certificate Secret of that role. The owner's
is mounted by the migration Job alone.
*/}}
{{- define "url-shortener.pgSharedClientSecret" -}}
{{- if eq .owner true -}}
{{- required "postgres.ownerSecret is the owner role's client certificate Secret" .root.Values.postgres.ownerSecret -}}
{{- else -}}
{{- required "postgres.appSecret is the app role's client certificate Secret" .root.Values.postgres.appSecret -}}
{{- end -}}
{{- end -}}

{{/*
dbClientMountPath: where a role's client certificate and key are mounted on
the shared cluster, as a DIRECTORY (never a subPath, so a renewed certificate
reaches the next connection).
*/}}
{{- define "url-shortener.dbClientMountPath" -}}
/etc/url-shortener-pg-client
{{- end -}}

{{/*
dbCredVolume and dbCredMount: the credential a pod signs in with. On the
shared cluster, the role's client certificate; otherwise the role's password
(dbPasswordVolume). Takes (dict "root" $ "owner" bool "role" <role block>).
*/}}
{{- define "url-shortener.dbCredVolume" -}}
{{- if include "url-shortener.pgShared" .root -}}
- name: database-client
  secret:
    secretName: {{ include "url-shortener.pgSharedClientSecret" . }}
    defaultMode: 0440
    items:
      - key: tls.crt
        path: tls.crt
      - key: tls.key
        path: tls.key
{{- else -}}
{{- include "url-shortener.dbPasswordVolume" .role -}}
{{- end -}}
{{- end -}}

{{- define "url-shortener.dbCredMount" -}}
{{- if include "url-shortener.pgShared" . -}}
- name: database-client
  mountPath: {{ include "url-shortener.dbClientMountPath" . }}
  readOnly: true
{{- else -}}
{{- include "url-shortener.dbPasswordMount" . -}}
{{- end -}}
{{- end -}}

{{/*
atoomDatabase: the ADDITIONAL database of the release's cluster, the one that
holds the quota counters, as the platform hands it under
`postgres.extraDatabases.atoom`: host, database, ownerSecret, appSecret and an
optional serverCASecret (the same keys as the release's own explicit interface).
Renders its JSON, or NOTHING when the key is absent. That presence is the one
fact every use of the second database is gated on: no mount, no environment, no
migration step exists in a release that does not have the key.

Its connection is its own: host, database, certificate Secrets, and a server CA
that is the entry's own or, left out, the release's postgres.serverCASecret.
*/}}
{{- define "url-shortener.atoomDatabase" -}}
{{- $e := dig "extraDatabases" "atoom" dict (.Values.postgres | default dict) -}}
{{- if $e -}}{{- toJson $e -}}{{- end -}}
{{- end -}}

{{/*
quotaMode: off, admin or on. Absent is off.
*/}}
{{- define "url-shortener.quotaMode" -}}
{{- (.Values.quota | default dict).mode | default "off" -}}
{{- end -}}

{{/*
atoomCounters: the ADDITIONAL database, for the component that COUNTS (`urls`),
and only while quota.mode is admin or on. Renders its JSON, or nothing: with the
mode off the service opens no second database and is handed no part of one.
With the mode on and no database the render is refused, because the service
would refuse to start and a render is the cheaper place to say so.
*/}}
{{- define "url-shortener.atoomCounters" -}}
{{- $mode := include "url-shortener.quotaMode" . -}}
{{- if ne $mode "off" -}}
{{- $a := include "url-shortener.atoomDatabase" . -}}
{{- if not $a -}}
{{- fail (printf "quota.mode %q needs the counters' database: postgres.extraDatabases.atoom is not set. Set it (the platform hands it), or leave quota.mode off" $mode) -}}
{{- end -}}
{{- $a -}}
{{- end -}}
{{- end -}}

{{/*
atoomClientMountPath and atoomCAMountPath: where the additional database's
client certificate and server CA are mounted, as DIRECTORIES (never a subPath),
beside and never over the main database's.
*/}}
{{- define "url-shortener.atoomClientMountPath" -}}
/etc/url-shortener-atoom-pg-client
{{- end -}}

{{- define "url-shortener.atoomCAMountPath" -}}
/etc/url-shortener-atoom-pg-ca
{{- end -}}

{{/*
atoomDBEnv: the libpq environment of the additional database, with every name
prefixed ATOOM_ (the binary reads them with that prefix, so the second
connection is built by the same client as the first, and has the same
refusals). Parts, never a URL; verify-full; a client certificate and no
password. The roles are <database>_owner and <database>_app, the database
release's slot names, as for the main database.

Takes (dict "root" $ "component" <name> "owner" bool).
*/}}
{{- define "url-shortener.atoomDBEnv" -}}
{{- $a := include "url-shortener.atoomDatabase" .root | fromJson -}}
{{- $db := required "postgres.extraDatabases.atoom.database is the additional database" $a.database -}}
- name: ATOOM_PGHOST
  value: {{ required "postgres.extraDatabases.atoom.host is the additional database's read-write Service" $a.host | quote }}
- name: ATOOM_PGPORT
  value: "5432"
- name: ATOOM_PGDATABASE
  value: {{ $db | quote }}
- name: ATOOM_PGUSER
  value: {{ printf "%s_%s" $db (ternary "owner" "app" (eq .owner true)) | quote }}
- name: ATOOM_PGSSLMODE
  value: verify-full
- name: ATOOM_PGSSLROOTCERT
  value: {{ include "url-shortener.atoomCAMountPath" .root }}/ca.crt
- name: ATOOM_PGSSLCERT
  value: {{ include "url-shortener.atoomClientMountPath" .root }}/tls.crt
- name: ATOOM_PGSSLKEY
  value: {{ include "url-shortener.atoomClientMountPath" .root }}/tls.key
- name: ATOOM_PGAPPNAME
  value: {{ printf "%s-%s-atoom" (include "url-shortener.name" .root) .component | quote }}
{{- end -}}

{{/*
atoomDBVolumes and atoomDBMounts: the additional database's server CA and the
role's client certificate. The server CA is the entry's own serverCASecret, or
the release's. The owner's certificate is mounted by the migration Job alone,
the app's by `urls` alone.

Takes (dict "root" $ "owner" bool).
*/}}
{{- define "url-shortener.atoomDBVolumes" -}}
{{- $a := include "url-shortener.atoomDatabase" .root | fromJson -}}
{{- $ca := $a.serverCASecret -}}
{{- if not $ca -}}
{{- $ca = required "postgres.serverCASecret (or postgres.extraDatabases.atoom.serverCASecret) is the Secret of the server CA of the additional database" (dig "serverCASecret" "" (.root.Values.postgres | default dict)) -}}
{{- end }}
- name: atoom-database-ca
  secret:
    secretName: {{ $ca }}
    defaultMode: 0440
    items:
      - key: ca.crt
        path: ca.crt
- name: atoom-database-client
  secret:
    secretName: {{ if eq .owner true }}{{ required "postgres.extraDatabases.atoom.ownerSecret is the owner role's client certificate Secret" $a.ownerSecret }}{{ else }}{{ required "postgres.extraDatabases.atoom.appSecret is the app role's client certificate Secret" $a.appSecret }}{{ end }}
    defaultMode: 0440
    items:
      - key: tls.crt
        path: tls.crt
      - key: tls.key
        path: tls.key
{{- end -}}

{{- define "url-shortener.atoomDBMounts" -}}
- name: atoom-database-ca
  mountPath: {{ include "url-shortener.atoomCAMountPath" . }}
  readOnly: true
- name: atoom-database-client
  mountPath: {{ include "url-shortener.atoomClientMountPath" . }}
  readOnly: true
{{- end -}}

{{/*
dbTLSMode: verify-full, always. The client library refuses anything weaker,
so a chart that could still render `require` would render a Deployment that
cannot start. `require` is refused here with the reason, and the root the
server certificate chains to is required: the platform provides it, the chart
never creates it.

The value is kept (it is what a platform that set it already passes) and
accepts only the one setting it ever reaches.
*/}}
{{- define "url-shortener.dbTLSMode" -}}
{{- $mode := .Values.database.tls.mode | default "verify-full" -}}
{{- if ne $mode "verify-full" -}}
{{- fail (printf "database.tls.mode %q is refused: the database client verifies the server (verify-full) or does not connect. Unset it, and give database.tls.rootCA.configMapName" $mode) -}}
{{- end -}}
{{- if not .Values.database.tls.rootCA.configMapName -}}
{{- fail "database.tls.rootCA.configMapName is required: the ConfigMap holding the root the database server certificate chains to (the client verifies it, always)" -}}
{{- end -}}
{{- $mode -}}
{{- end -}}

{{/*
dbHost: the name the server certificate carries is the fully-qualified one
only, so a short name becomes `<host>.<namespace>.svc.<clusterDomain>`. A host
that already has a dot is taken to be qualified and left alone.
*/}}
{{- define "url-shortener.dbHost" -}}
{{- $_ := include "url-shortener.dbTLSMode" . -}}
{{- if not (contains "." .Values.database.host) -}}
{{- printf "%s.%s.svc.%s" .Values.database.host .Release.Namespace (.Values.database.clusterDomain | default "cluster.local") -}}
{{- else -}}
{{- .Values.database.host -}}
{{- end -}}
{{- end -}}

{{/*
dbCAMountPath: where the root is mounted, as a DIRECTORY (never a subPath,
which a rotation of the ConfigMap would not reach).
*/}}
{{- define "url-shortener.dbCAMountPath" -}}
/etc/url-shortener-pg-ca
{{- end -}}

{{/*
dbPasswordMountPath: where a role's password is mounted, as a DIRECTORY
holding one file, `password`. A directory, never a subPath, for the same
reason as the root: a rotated Secret reaches a running pod.
*/}}
{{- define "url-shortener.dbPasswordMountPath" -}}
/etc/url-shortener-pg-password
{{- end -}}

{{- define "url-shortener.dbCAVolume" -}}
{{- if include "url-shortener.pgShared" . -}}
- name: database-ca
  secret:
    secretName: {{ required "postgres.serverCASecret is the Secret of the shared cluster's server CA" .Values.postgres.serverCASecret }}
    items:
      - key: ca.crt
        path: ca.crt
{{- else -}}
{{- $_ := include "url-shortener.dbTLSMode" . -}}
- name: database-ca
  configMap:
    name: {{ .Values.database.tls.rootCA.configMapName }}
{{- end -}}
{{- end -}}

{{- define "url-shortener.dbCAMount" -}}
- name: database-ca
  mountPath: {{ include "url-shortener.dbCAMountPath" . }}
  readOnly: true
{{- end -}}

{{/*
A role's password, as a file from the Secret that holds it.

The chart takes the NAME of a secret, never a value: a chart that generated a
password would put it in the release's own stored manifest, where anyone who
can read a release can read the password. The credential is the same Secret
and key as before; only how it reaches the process changed (a file, which the
client re-reads, instead of a variable, which is read once).

Takes the role block (.Values.database.owner or .Values.database.app), so the
migration and the services cannot accidentally be handed the same credential.
*/}}
{{- define "url-shortener.dbPasswordVolume" -}}
- name: database-password
  secret:
    secretName: {{ .passwordSecret }}
    defaultMode: 0440
    items:
      - key: {{ .passwordKey | default "password" }}
        path: password
{{- end -}}

{{- define "url-shortener.dbPasswordMount" -}}
- name: database-password
  mountPath: {{ include "url-shortener.dbPasswordMountPath" . }}
  readOnly: true
{{- end -}}

{{/*
The account ONE component runs as. EVERY component has its own, always:
`redirect`, `urls`, `web`, `stat` and `log` never share an account, because a
workload identity is namespace plus account, and a shared account makes two
components indistinguishable to an allow-list.

The order: `serviceAccount.components.<component>.name`; for `log` only,
`serviceAccount.app.name` (the account a platform already bound a cloud role
to for the archive bucket, which is still log's own account: nothing else
runs as it); then `<release>-<component>`.

Takes the root context and the component name.
*/}}
{{- define "url-shortener.componentServiceAccountName" -}}
{{- $sa := .root.Values.serviceAccount -}}
{{- $own := (get ($sa.components | default dict) .component | default dict).name -}}
{{- if $own -}}
{{- $own -}}
{{- else if and (eq .component "log") $sa.app.name -}}
{{- $sa.app.name -}}
{{- else -}}
{{- printf "%s-%s" (include "url-shortener.name" .root) .component -}}
{{- end -}}
{{- end -}}

{{/*
Whether `log`'s account is the IDENTITY account, which url-shortener-infra
renders on a primary install (delivery interface step 13) and this chart
therefore does not.

`tier` is the one url-shortener-infra reads, with the same two values and the
same meaning, and the platform hands both charts the same one. A `test`
install has no Pod Identity association to wait for, so this chart renders its
account as it always did.

Renders "true" or nothing.
*/}}
{{- define "url-shortener.identityInInfra" -}}
{{- if eq .Values.tier "primary" -}}
true
{{- end -}}
{{- end -}}

{{/*
Refuses two workloads sharing an account: an identity must name ONE
component, and a shared name quietly turns an allow-list for `web` into one
for `stat` too. The migration counts, so its rights stay off the request path.
*/}}
{{- define "url-shortener.checkComponentAccounts" -}}
{{- $seen := dict -}}
{{- range (list "redirect" "urls" "web" "stat" "log") -}}
{{- $n := include "url-shortener.componentServiceAccountName" (dict "root" $ "component" .) -}}
{{- if hasKey $seen $n -}}
{{- fail (printf "serviceAccount: %s and %s would both run as %q; every component needs its own account, or the identity cannot tell them apart" (get $seen $n) . $n) -}}
{{- end -}}
{{- $_ := set $seen $n . -}}
{{- end -}}
{{- if .Values.prober.enabled -}}
{{- $pr := include "url-shortener.proberServiceAccountName" . -}}
{{- if hasKey $seen $pr -}}
{{- fail (printf "serviceAccount: %s and the prober would both run as %q; the prober needs an account of its own, so an allow-list can name it alone" (get $seen $pr) $pr) -}}
{{- end -}}
{{- end -}}
{{- $m := include "url-shortener.migrateServiceAccountName" . -}}
{{- if hasKey $seen $m -}}
{{- fail (printf "serviceAccount: %s and the migration would both run as %q; the migration's rights must stay off the request path" (get $seen $m) $m) -}}
{{- end -}}
{{- end -}}

{{/*
Refuses a web account that anything else could be running as, once `urls`
grants LimitsService to it (`limits.peers`). The grant is an ACCOUNT, so every
pod that runs as that account may set and delete a customer's limit: a web
account shared with `stat`, the prober, the migration or any other component of
this release, or the namespace's `default` account (which every pod without its
own account runs as), would hand the grant to all of them, and nothing else
would say so. checkComponentAccounts refuses most of these already, but only for
workloads that are on; this refuses them whether or not they are, because the
prober or a hook can be switched on later and the account is the grant.

Takes the root context; returns nothing, or fails.
*/}}
{{- define "url-shortener.checkWebAccountForLimits" -}}
{{- $web := include "url-shortener.componentServiceAccountName" (dict "root" . "component" "web") -}}
{{- if eq $web "default" -}}
{{- fail "serviceAccount.components.web.name is \"default\": the URL service admits the web account to the limits service, and every pod of the namespace without an account of its own runs as \"default\". Give the web component an account of its own." -}}
{{- end -}}
{{- range (list "redirect" "urls" "stat" "log") -}}
{{- if eq $web (include "url-shortener.componentServiceAccountName" (dict "root" $ "component" .)) -}}
{{- fail (printf "serviceAccount: web and %s would both run as %q, and the URL service admits that account to the limits service, so %s could change a customer's limit. Give the web component an account of its own." . $web .) -}}
{{- end -}}
{{- end -}}
{{- if eq $web (include "url-shortener.proberServiceAccountName" .) -}}
{{- fail (printf "serviceAccount: web and the prober would both run as %q, and the URL service admits that account to the limits service, so the prober could change a customer's limit. Give the web component an account of its own." $web) -}}
{{- end -}}
{{- if eq $web (include "url-shortener.migrateServiceAccountName" .) -}}
{{- fail (printf "serviceAccount: web and the migration would both run as %q, and the URL service admits that account to the limits service, so the migration could change a customer's limit. Give the web component an account of its own." $web) -}}
{{- end -}}
{{- end -}}

{{- define "url-shortener.migrateServiceAccountName" -}}
{{- .Values.serviceAccount.migrate.name | default (printf "%s-migrate" (include "url-shortener.name" .)) -}}
{{- end -}}

{{/*
Whether the transport is authenticated at all. Everything TLS-shaped in this
chart is behind this, so that the default render is byte-identical to one
from a chart that had never heard of it — which is what a golden proves.
*/}}
{{- define "url-shortener.tlsOn" -}}
{{- /* Both modes are read BEFORE `or` sees either: `or` stops at the first true operand, and a strict redirect must be refused even when urls already said on. */ -}}
{{- $urls := include "url-shortener.tlsMode" (dict "root" . "component" "urls") -}}
{{- $redirect := include "url-shortener.tlsMode" (dict "root" . "component" "redirect") -}}
{{- if or (ne $urls "off") (ne $redirect "off") }}yes{{ end -}}
{{- end -}}

{{/*
The transport mode ONE serving component runs in: its own
`tls.components.<name>.mode` when set, otherwise the release-wide `tls.mode`.

Only the two components that SERVE an authenticated boundary have a mode of
their own: `urls`, called in-cluster by web, stat and the test Job, and
`redirect`. `web` and `stat` only call out, so for them there is no third
state and no mode to choose (see _components.tpl).

`redirect` is refused `strict`, whichever way it got there. It is fronted by
a gateway, which terminates TLS at the edge and forwards cleartext, so a
strict redirect would refuse the only caller it has. The schema refuses it
written down; this refuses it INHERITED, which a schema cannot see — a
release-wide `tls.mode: strict` with no override for redirect.
*/}}
{{- define "url-shortener.tlsMode" -}}
{{- $components := .root.Values.tls.components | default dict -}}
{{- $own := get (get $components .component | default dict) "mode" -}}
{{- $mode := $own | default .root.Values.tls.mode -}}
{{- if and (eq .component "redirect") (eq $mode "strict") -}}
{{- fail "redirect cannot be strict: it is fronted by a gateway that terminates TLS and forwards cleartext, so a strict redirect refuses its only caller. Set tls.mode to permissive (or off) and tls.components.urls.mode to strict to make only the URL service strict" -}}
{{- end -}}
{{- $mode -}}
{{- end -}}

{{/*
Whether the components that only CALL the URL service (`web`, `stat`)
present an identity: exactly when the URL service authenticates at all.
*/}}
{{- define "url-shortener.urlsClientTLSOn" -}}
{{- if ne (include "url-shortener.tlsMode" (dict "root" . "component" "urls")) "off" }}yes{{ end -}}
{{- end -}}

{{/*
The token a component authenticates to the broker with.

A PROJECTED ServiceAccount token, which the pod cannot forge and which
expires on its own — not a secret mounted from somewhere, and not a
credential this chart or its values ever hold. The platform says which
audience the broker demands; everything else follows from that.

Empty audience renders nothing, which is a broker that admits anonymous
clients. That is what a local one does, and what a laptop needs.
*/}}
{{/*
Whether redirect authenticates to the broker with its workload identity
(`events.tls.enabled`) instead of a token. It needs the identity to exist, so
it is refused where redirect has none: TLS to a broker that verifies clients,
with no client certificate, fails at the handshake with an error that names
neither setting.
*/}}
{{- define "url-shortener.eventsIdentityOn" -}}
{{- if .Values.events.tls.enabled -}}
{{- if eq (include "url-shortener.tlsMode" (dict "root" . "component" "redirect")) "off" -}}
{{- fail "events.tls.enabled presents redirect's workload identity to the broker, but redirect has none: set tls.mode (or tls.components.redirect.mode) to permissive so an identity is mounted" -}}
{{- end -}}
{{- if not .Values.events.tls.caConfigMap -}}
{{- fail "events.tls.caConfigMap is required when events.tls.enabled: the trust bundle the broker's certificate is verified against" -}}
{{- end -}}
yes
{{- end -}}
{{- end -}}

{{/*
The broker's trust bundle, mounted into redirect when it authenticates with
its identity. A ConfigMap volume: the platform writes it, this only reads it.
*/}}
{{- define "url-shortener.eventsCAVolume" -}}
{{- if include "url-shortener.eventsIdentityOn" . }}
- name: events-ca
  configMap:
    name: {{ .Values.events.tls.caConfigMap }}
{{- end }}
{{- end -}}

{{- define "url-shortener.eventsCAMount" -}}
{{- if include "url-shortener.eventsIdentityOn" . }}
- name: events-ca
  mountPath: /var/run/events-ca
  readOnly: true
{{- end }}
{{- end -}}

{{- define "url-shortener.eventsTokenVolume" -}}
{{- with .Values.events.auth.audience -}}
- name: events-token
  projected:
    sources:
      - serviceAccountToken:
          audience: {{ . | quote }}
          expirationSeconds: {{ $.Values.events.auth.expirationSeconds | default 3600 }}
          path: token
{{- end }}
{{- end -}}

{{- define "url-shortener.eventsTokenMount" -}}
{{- with .Values.events.auth.audience -}}
- name: events-token
  mountPath: /var/run/events
  readOnly: true
{{- end }}
{{- end -}}

{{/*
The name THIS install is known by, across both charts of the pair.

Mirrors url-shortener-infra's "url-shortener-infra.installName" exactly,
because it exists to answer the same question the other chart answers for
itself: what is this release called, for the purpose of the stream it
connects to. Defaulting to this chart's own release name is what makes a
standalone install work with nothing set; a platform giving the two
releases different names sets this to the infrastructure release's own
installName, on both charts, identically.

REFUSED, not sanitised, when it is not a safe shape — see the other
chart's helper for why: this is a plain string a caller can set to
anything, unlike `.Release.Namespace` and `.Release.Name`, and it is
folded into the NATS subject and durable names below.
*/}}
{{- define "url-shortener.installName" -}}
{{- $name := .Values.installName | default .Release.Name -}}
{{- if not (regexMatch "^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$" $name) -}}
{{- fail (printf "installName %q must be a lowercase name of letters, digits and hyphens, at most 40 characters: it is folded into a NATS subject and durable consumer name, which is why this refuses it instead of lower-casing or truncating it for you" $name) -}}
{{- end -}}
{{- $name -}}
{{- end -}}

{{/*
The tenant scope every cluster-global name below derives from.

MUST MATCH url-shortener-infra/templates/_helpers.tpl's
"url-shortener-infra.eventsScope" — read that comment for why namespace
and install name together are the smallest pair that separates both
collision shapes, and why this is computed rather than taken as a value
(platform.md's naming rule; the name is this project's own convention,
not a platform's).
*/}}
{{- define "url-shortener.eventsScope" -}}
{{- printf "%s-%s" .Release.Namespace (include "url-shortener.installName" .) -}}
{{- end -}}

{{/*
The JetStream stream this chart CONNECTS to (platform.md rule 6, "found,
not made") and the two subjects it reads and writes on it. Computed by the
SAME formula as url-shortener-infra's "url-shortener-infra.eventsStream",
"...redirectSubject" and "...requestSubject" — not passed as a value,
because agreement by formula is what makes the two charts's names equal
without either release knowing the other's.
*/}}
{{- define "url-shortener.eventsStream" -}}
{{- printf "%s-events" (include "url-shortener.eventsScope" .) -}}
{{- end -}}

{{- define "url-shortener.redirectSubject" -}}
{{- printf "%s.redirect" (include "url-shortener.eventsScope" .) -}}
{{- end -}}

{{- define "url-shortener.requestSubject" -}}
{{- printf "%s.log" (include "url-shortener.eventsScope" .) -}}
{{- end -}}

{{/*
Durable consumer names, one per consuming component.

NATS only requires a durable name to be unique WITHIN its stream, and
this install's stream is already scoped to it — a durable name of just
"stat" would not collide on the broker. It is scoped anyway, because
every other cluster-global name here comes from one formula, and a
component suffix is cheap to add beside it: one rule for the whole
family is one fewer thing a reader has to remember is the exception.
This pair is internal to this chart alone — the infrastructure chart
renders no consumer, so there is nothing on its side to match.
*/}}
{{- define "url-shortener.statConsumer" -}}
{{- printf "%s-stat" (include "url-shortener.eventsScope" .) -}}
{{- end -}}

{{- define "url-shortener.logConsumer" -}}
{{- printf "%s-log" (include "url-shortener.eventsScope" .) -}}
{{- end -}}

{{/*
Whether this render is the alert rules ALONE (alerts.remote.enabled): an install
that runs on another cluster and is evaluated where the shared store's
evaluator runs needs the rules and nothing else, so every other template here
renders nothing under it. Empty when off.
*/}}
{{- define "url-shortener.alertsRemote" -}}
{{- if and .Values.alerts .Values.alerts.remote .Values.alerts.remote.enabled -}}true{{- end -}}
{{- end -}}

{{/*
The label matchers every alert expression starts with: the install's
namespace on the cluster that runs it and, remotely, the cluster itself (the
shared store holds many). Takes (dict "root" $ "namespace" <the namespace>).
*/}}
{{- define "url-shortener.alertSelector" -}}
{{- if include "url-shortener.alertsRemote" .root -}}
k8s_cluster_name="{{ .root.Values.alerts.remote.clusterName }}", {{ end -}}
k8s_namespace_name="{{ .namespace }}"
{{- end -}}

{{/*
What every alert carries: the severity it sets, the cluster when the rule is
evaluated away from it, and the platform's own labels (alerts.alertLabels).
Takes (dict "severity" "cluster" "extra").
*/}}
{{- define "url-shortener.alertLabels" -}}
severity: {{ .severity }}
{{- if .cluster }}
k8s_cluster_name: {{ .cluster | quote }}
{{- end }}
{{- range $k, $v := .extra }}
{{ $k }}: {{ $v | quote }}
{{- end }}
{{- end -}}

{{/*
How much redundancy the cluster wants, as the platform states it (delivery
interface step 14): `single` or `high`. Absent means `single`; anything else is
refused, so a typo cannot quietly give a cluster the wrong number of replicas.
*/}}
{{- define "url-shortener.availability" -}}
{{- $a := .Values.availability | default "single" -}}
{{- if not (has $a (list "single" "high")) -}}
{{- fail (printf "availability %q is not one of single, high" $a) -}}
{{- end -}}
{{- $a -}}
{{- end -}}

{{/*
The replicas of ONE component: an explicit `replicas.<component>` wins, and
otherwise `availability` decides (single: one, high: two). Takes
(dict "root" $ "component" <name>).
*/}}
{{- define "url-shortener.replicas" -}}
{{- $replicas := .root.Values.replicas | default dict -}}
{{- $own := get $replicas .component -}}
{{- if not (hasKey $replicas .component) -}}
{{- ternary 2 1 (eq (include "url-shortener.availability" .root) "high") -}}
{{- else -}}
{{- $own -}}
{{- end -}}
{{- end -}}

{{/*
The five long-running components, as a JSON list. ONE list for what the chart
renders as a component (templates/components.yaml, "url-shortener.components")
and for what a PodDisruptionBudget covers (templates/poddisruptionbudget.yaml),
so a component added here is sized and budgeted together. The prober is
not one: it is a single replica by construction (templates/prober.yaml).
*/}}
{{- define "url-shortener.componentNames" -}}
{{- toJson (list "redirect" "urls" "web" "stat" "log") -}}
{{- end -}}

{{/*
Whether the PodDisruptionBudgets render: an explicit `disruption.enabled` wins,
and otherwise `availability: high` does. A budget on a single replica would
only wedge the drain of its node, so `single` renders none.
*/}}
{{- define "url-shortener.disruptionOn" -}}
{{- $disruption := .Values.disruption | default dict -}}
{{- $en := get $disruption "enabled" -}}
{{- if not (hasKey $disruption "enabled") -}}
{{- if eq (include "url-shortener.availability" .) "high" }}yes{{ end -}}
{{- else if $en }}yes{{ end -}}
{{- end -}}

{{/*
The credential of the schema migration, and the ONLY route the owner's password
takes into this chart (delivery interface step 15): `database.migration.*`,
read by the migration Job and by nothing else. `database.owner.*` is the
deprecated spelling of the same thing and is read only when `migration` leaves
the key unset. Renders JSON: role, passwordSecret, passwordKey.
*/}}
{{- define "url-shortener.migrationDatabase" -}}
{{- if include "url-shortener.pgShared" . -}}
{{- dict "role" (include "url-shortener.pgSharedRole" (dict "root" . "owner" true)) | toJson -}}
{{- else -}}
{{- $m := .Values.database.migration | default dict -}}
{{- $o := .Values.database.owner | default dict -}}
{{- $secret := $m.passwordSecret | default $o.passwordSecret -}}
{{- if not $secret -}}
{{- fail "database.migration.passwordSecret is required: the Secret holding the owner's password, mounted by the migration Job alone" -}}
{{- end -}}
{{- dict "role" ($m.role | default $o.role | default "url_shortener_owner") "passwordSecret" $secret "passwordKey" ($m.passwordKey | default $o.passwordKey | default "password") | toJson -}}
{{- end -}}
{{- end -}}

{{/*
The prober's own name, and the account it runs as under the transport identity:
`prober.serviceAccount.name`, or `<release>-prober`. A separate account from
every component's, so an allow-list can name it alone.
*/}}
{{- define "url-shortener.proberName" -}}
{{- printf "%s-prober" (include "url-shortener.name" .) -}}
{{- end -}}

{{/*
The audience the PROBER's workload token is projected for, or nothing: the
prober sends a token only when `prober.workloadToken.audience` names one. The
token is only ever sent over TLS or to the peer listener
(`workloadToken.peerListener.mode: call`), so naming an audience with neither
is refused rather than rendered as a volume nothing uses.
*/}}
{{- define "url-shortener.proberTokenAudience" -}}
{{- $aud := (.Values.prober.workloadToken | default dict).audience -}}
{{- if and .Values.prober.enabled $aud -}}
{{- if not (or (include "url-shortener.tlsOn" .) (include "url-shortener.callsPeerListener" .)) -}}
{{- fail "prober.workloadToken.audience needs tls.mode permissive or strict, or workloadToken.peerListener.mode call: the token is sent over TLS or to the peer listener only, so with neither there is nothing for it to reach" -}}
{{- end -}}
{{- $aud -}}
{{- end -}}
{{- end -}}

{{/*
The projected token volume and its mount of the prober, as YAML lists, empty
without an audience. 600 s, the shortest the kubelet will project is 10
minutes, and the receiver caps a token's lifetime at what its issuer entry
says (`workloadToken.issuers[].maxLifetimeSeconds`: 600 for a cluster issuer).
*/}}
{{- define "url-shortener.proberTokenVolume" -}}
{{- with include "url-shortener.proberTokenAudience" . -}}
- name: workload-token
  projected:
    sources:
      - serviceAccountToken:
          audience: {{ . | quote }}
          expirationSeconds: 600
          path: token
{{- end }}
{{- end -}}

{{- define "url-shortener.proberTokenMount" -}}
{{- if include "url-shortener.proberTokenAudience" . -}}
- name: workload-token
  mountPath: /var/run/workload-token
  readOnly: true
{{- end }}
{{- end -}}

{{/*
The audience the workload token of `web` or `stat` is projected for, or
nothing: each sends a token to `urls` only when `<component>.workloadToken.audience`
names one, exactly as the prober does (one key per caller, because each runs as
its own account and each is switched on on its own). The token is only ever
sent over TLS, which these two speak to `urls` exactly when `urls`'s own
transport is on, or to the peer listener (`workloadToken.peerListener.mode:
call`), so naming an audience with neither is refused rather than rendered as
a volume nothing uses.

Takes (dict "root" $ "component" "web"|"stat").
*/}}
{{- define "url-shortener.callerTokenAudience" -}}
{{- $block := get .root.Values .component | default dict -}}
{{- $aud := ($block.workloadToken | default dict).audience -}}
{{- if $aud -}}
{{- if not (or (include "url-shortener.urlsClientTLSOn" .root) (include "url-shortener.callsPeerListener" .root)) -}}
{{- fail (printf "%s.workloadToken.audience needs the transport on for urls (tls.mode or tls.components.urls.mode permissive or strict), or workloadToken.peerListener.mode call: the token is sent over TLS or to the peer listener only, so with neither there is nothing for it to reach" .component) -}}
{{- end -}}
{{- $aud -}}
{{- end -}}
{{- end -}}

{{/*
The projected token volume and its mount of `web` or `stat`, as YAML lists,
empty without an audience. The same volume as the prober's (600 s, the
shortest the kubelet will project is 10 minutes), at the same path.
Takes (dict "root" $ "component" "web"|"stat").
*/}}
{{- define "url-shortener.callerTokenVolume" -}}
{{- with include "url-shortener.callerTokenAudience" . -}}
- name: workload-token
  projected:
    sources:
      - serviceAccountToken:
          audience: {{ . | quote }}
          expirationSeconds: 600
          path: token
{{- end }}
{{- end -}}

{{- define "url-shortener.callerTokenMount" -}}
{{- if include "url-shortener.callerTokenAudience" . -}}
- name: workload-token
  mountPath: /var/run/workload-token
  readOnly: true
{{- end }}
{{- end -}}

{{/*
The `workloadToken` block of the configuration of `web` or `stat`, as JSON:
`null` without an audience, which renders NO key at all, so a release that
never set it is byte for byte what it was. Takes (dict "root" $ "component" <n>).
*/}}
{{- define "url-shortener.callerTokenConfig" -}}
{{- if include "url-shortener.callerTokenAudience" . -}}
{{- $token := dict "tokenFile" "/var/run/workload-token/token" -}}
{{- if include "url-shortener.callsPeerListener" .root -}}{{- $_ := set $token "plainHTTP" true -}}{{- end -}}
{{- toJson $token -}}
{{- else -}}
null
{{- end -}}
{{- end -}}

{{/*
The issuer of THIS release's own accounts: `workloadToken.ownIssuer`, or the
one issuer listed when there is one. With more than one the chart cannot know
which signs for its cluster, and a guess would grant LimitsService to an
account of the same name in another cluster, so it has to be said.
*/}}
{{- define "url-shortener.ownIssuer" -}}
{{- $w := .Values.workloadToken | default dict -}}
{{- $names := list -}}
{{- range $w.issuers -}}{{- $names = append $names .issuer -}}{{- end -}}
{{- if $w.ownIssuer -}}
{{- if not (has $w.ownIssuer $names) -}}
{{- fail (printf "workloadToken.ownIssuer: %q is not one of workloadToken.issuers" $w.ownIssuer) -}}
{{- end -}}
{{- $w.ownIssuer -}}
{{- else if eq (len $names) 1 -}}
{{- first $names -}}
{{- else -}}
{{- fail (printf "workloadToken.ownIssuer is required with workloadToken.peerListener once workloadToken.issuers lists %d issuers: it names the one that signs for this release's own accounts" (len $names)) -}}
{{- end -}}
{{- end -}}

{{/*
One of this release's own accounts as its workload token names it, as JSON:
{issuer, subject}. Takes (dict "root" $ "account" <ServiceAccount name>).
*/}}
{{- define "url-shortener.ownCaller" -}}
{{- toJson (dict "issuer" (include "url-shortener.ownIssuer" .root) "subject" (printf "system:serviceaccount:%s:%s" .root.Release.Namespace .account)) -}}
{{- end -}}

{{/*
The state of the peer listener that needs no certificate
(`workloadToken.peerListener.mode`): `serve` or `call`, and nothing while it is
off, which renders nothing at all of it.

  serve  `urls` and `redirect` listen on `peerListener.port` as well: plain
         HTTP, admitting by a workload token only. Nobody dials it yet.
  call   `web`, `stat` and the prober dial it, with their token and without a
         certificate. What else the two serve is still up to `tls`.

The listener has no handshake to stop a stranger, so everything that keeps one
out is checked here, before anything renders: tokens are on, the network
policies of both servers are on, and the release's own callers are admitted
and send the token `urls` asks for. A release that lacks one of these would
come up with every call refused, or with the port open to the namespace.
*/}}
{{- define "url-shortener.peerListener" -}}
{{- $root := . -}}
{{- $w := .Values.workloadToken | default dict -}}
{{- $peer := $w.peerListener | default dict -}}
{{- $mode := $peer.mode | default "off" -}}
{{- if ne $mode "off" -}}
{{- if eq ($w.mode | default "off") "off" -}}
{{- fail (printf "workloadToken.peerListener.mode %s needs workloadToken.mode dual or token: that listener admits by a workload token only" $mode) -}}
{{- end -}}
{{- if and (eq $mode "serve") (eq (include "url-shortener.tlsMode" (dict "root" . "component" "urls")) "off") -}}
{{- fail "workloadToken.peerListener.mode serve needs the transport on for urls (tls.mode or tls.components.urls.mode permissive or strict): with it off, web and stat have to use the peer listener. Set workloadToken.peerListener.mode to call first, and turn the transport off after that" -}}
{{- end -}}
{{- range (list "urls" "redirect") -}}
{{- if not ((get ($root.Values.networkPolicy | default dict) . | default dict).enabled) -}}
{{- fail (printf "workloadToken.peerListener.mode %s needs networkPolicy.%s.enabled: the peer listener has no handshake that stops a stranger, so the network has to name who may reach it" $mode .) -}}
{{- end -}}
{{- end -}}
{{- $port := int $peer.port -}}
{{- if or (lt $port 1024) (gt $port 65535) -}}
{{- fail (printf "workloadToken.peerListener.port must be a port from 1024 to 65535, not %d" $port) -}}
{{- end -}}
{{- if has $port (list 7070 8080 (int .Values.tls.port)) -}}
{{- fail (printf "workloadToken.peerListener.port %d is taken: 8080 is the ordinary listener, 7070 the probes, and tls.port the authenticated one" $port) -}}
{{- end -}}
{{- include "url-shortener.checkWebAccountForLimits" . -}}
{{- $issuer := include "url-shortener.ownIssuer" . -}}
{{- $listed := dict -}}
{{- range $w.callers -}}{{- $_ := set $listed (printf "%s %s" .issuer .subject) true -}}{{- end -}}
{{- $accounts := dict -}}
{{- range (list "web" "stat") -}}
{{- $_ := set $accounts . (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" .)) -}}
{{- end -}}
{{- if .Values.prober.enabled -}}{{- $_ := set $accounts "prober" (include "url-shortener.proberServiceAccountName" .) -}}{{- end -}}
{{- range $caller, $account := $accounts -}}
{{- $subject := printf "system:serviceaccount:%s:%s" $root.Release.Namespace $account -}}
{{- if not (hasKey $listed (printf "%s %s" $issuer $subject)) -}}
{{- fail (printf "workloadToken.peerListener.mode %s: workloadToken.callers does not list %q of %q, so the peer listener would refuse this release's %s" $mode $subject $issuer $caller) -}}
{{- end -}}
{{- if eq $mode "call" -}}
{{- if ne (((get $root.Values $caller).workloadToken | default dict).audience | default "") $w.audience -}}
{{- fail (printf "workloadToken.peerListener.mode call needs %s.workloadToken.audience to be workloadToken.audience (%q): the token is all this caller shows there" $caller $w.audience) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- $mode -}}
{{- end -}}
{{- end -}}

{{/* Whether `web`, `stat` and the prober dial the peer listener. */}}
{{- define "url-shortener.callsPeerListener" -}}
{{- if eq (include "url-shortener.peerListener" .) "call" }}yes{{ end -}}
{{- end -}}

{{/*
The address of the peer listener of `urls` or `redirect`: a Service of its own
(templates/peer-listener.yaml). Takes (dict "root" $ "component" <n>).
*/}}
{{- define "url-shortener.peerListenerAddress" -}}
{{- printf "http://%s-%s-peer:%d" (include "url-shortener.name" .root) .component (int .root.Values.workloadToken.peerListener.port) -}}
{{- end -}}

{{/*
The `workloadToken` block of one serving component's configuration (`urls` or
`redirect`), as JSON; `null` while the mode is off, which renders NO key at
all, so a release that never set it is byte for byte what it was.

Refused here, so a bad value is a render error and not a crash loop:
a mode that is not off without an audience, an issuer or a caller; a caller
whose issuer is not listed; a caller that is the ServiceAccount of `urls` or
`redirect` (a component must not admit itself) or any namespace's `default`
account; and a release whose components both run with the transport off and
without `workloadToken.peerListener`, which leaves no peer listener to guard. A
component whose own transport is off gets no block then (it has no peer
listener), and the other still does.

With `workloadToken.peerListener` on, both get the block and in it the address
of that listener. A component whose transport is off has nothing but the token
to go by, so its mode has to be `token`.

Takes (dict "root" $ "component" <n>).
*/}}
{{- define "url-shortener.workloadToken" -}}
{{- $root := .root -}}
{{- $w := $root.Values.workloadToken | default dict -}}
{{- $mode := $w.mode | default "off" -}}
{{- if ne $mode "off" -}}
{{- $urlsMode := include "url-shortener.tlsMode" (dict "root" $root "component" "urls") -}}
{{- $redirectMode := include "url-shortener.tlsMode" (dict "root" $root "component" "redirect") -}}
{{- $peerListener := include "url-shortener.peerListener" $root -}}
{{- if $peerListener -}}
{{- if and (ne $mode "token") (or (eq $urlsMode "off") (eq $redirectMode "off")) -}}
{{- fail (printf "workloadToken.mode %s needs tls.mode permissive or strict for urls and redirect: with the transport off no caller has a certificate, so set workloadToken.mode to token first" $mode) -}}
{{- end -}}
{{- else if and (eq $urlsMode "off") (eq $redirectMode "off") -}}
{{- fail (printf "workloadToken.mode %s needs tls.mode permissive or strict for urls or redirect, or workloadToken.peerListener: with the transport off there is no peer listener to guard" $mode) -}}
{{- end -}}
{{- if not $w.audience -}}{{- fail "workloadToken.audience is required once workloadToken.mode is not off" -}}{{- end -}}
{{- if not $w.issuers -}}{{- fail "workloadToken.issuers needs at least one issuer once workloadToken.mode is not off" -}}{{- end -}}
{{- if not $w.callers -}}{{- fail "workloadToken.callers needs at least one caller once workloadToken.mode is not off: an empty list admits no one" -}}{{- end -}}
{{- $own := dict -}}
{{- range (list "urls" "redirect") -}}
{{- $_ := set $own (printf "system:serviceaccount:%s:%s" $root.Release.Namespace (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" .))) . -}}
{{- end -}}
{{- $names := dict -}}
{{- $issuers := list -}}
{{- range $w.issuers -}}
{{- $_ := set $names .issuer true -}}
{{- $i := dict "issuer" .issuer -}}
{{- with .jwksURL -}}{{- $_ := set $i "jwksURL" . -}}{{- end -}}
{{- with .algorithms -}}{{- $_ := set $i "algorithms" . -}}{{- end -}}
{{- with .maxLifetimeSeconds -}}{{- $_ := set $i "maxLifetimeSeconds" . -}}{{- end -}}
{{- with .types -}}{{- $_ := set $i "types" . -}}{{- end -}}
{{- $issuers = append $issuers $i -}}
{{- end -}}
{{- range $w.callers -}}
{{- if not (hasKey $names .issuer) -}}{{- fail (printf "workloadToken.callers: the issuer %q of %q is not one of workloadToken.issuers" .issuer .subject) -}}{{- end -}}
{{- if hasKey $own .subject -}}{{- fail (printf "workloadToken.callers: %q is the ServiceAccount of this release's %s: a component must not admit itself" .subject (get $own .subject)) -}}{{- end -}}
{{- if hasSuffix ":default" .subject -}}{{- fail (printf "workloadToken.callers: %q is a namespace's default ServiceAccount, which every pod without an account of its own runs as" .subject) -}}{{- end -}}
{{- end -}}
{{- if or $peerListener (ne (include "url-shortener.tlsMode" (dict "root" $root "component" .component)) "off") -}}
{{- $block := dict
  "mode" $mode
  "audience" $w.audience
  "ownSubject" (printf "system:serviceaccount:%s:%s" $root.Release.Namespace (include "url-shortener.componentServiceAccountName" (dict "root" $root "component" .component)))
  "issuers" $issuers
  "callers" $w.callers -}}
{{- if $peerListener -}}{{- $_ := set $block "peerAddress" (printf ":%d" (int $w.peerListener.port)) -}}{{- end -}}
{{- toJson $block -}}
{{- else -}}
null
{{- end -}}
{{- else -}}
null
{{- end -}}
{{- end -}}

{{- define "url-shortener.proberServiceAccountName" -}}
{{- .Values.prober.serviceAccount.name | default (include "url-shortener.proberName" .) -}}
{{- end -}}

{{/*
The components of THIS release that call `urls`, as JSON: `web` and `stat`
always, and the prober when it is on. This is the list templates/networkpolicy.yaml
admits, and it is the same set the `urls` configuration grants in `tls.peers`
(see "url-shortener.config"): who the chart wired to the service is who the
network lets reach it. `redirect` and `log` never call it, so they are not in it.

A caller from OUTSIDE the release is not derivable from the release and is
named by the operator instead (`networkPolicy.urls.extraFrom`), as an outside
caller is named in `tls.peers.urls`.
*/}}
{{- define "url-shortener.urlsCallers" -}}
{{- $callers := list "web" "stat" -}}
{{- if .Values.prober.enabled -}}
{{- $callers = append $callers "prober" -}}
{{- end -}}
{{- toJson $callers -}}
{{- end -}}

{{/*
Whether this release sends audit records: `audit.enabled`, and not in an
ephemeral lane (a namespace named ci-* or emp-*) or a test namespace (one
named *-test), whatever the values say. Off renders nothing of audit at all,
so the render is what it was before the block existed.

On, what audit needs is refused here rather than at start-up: the customer
and the scope (no default for either: an install names its own), a broker audience to mint the token
for, and, while the prober runs, an identity on its calls to both components:
the transport's, or its workload token on the peer listener. The prober is
never metered, and its identity is the only way a component tells its calls
apart.

Renders "yes" or nothing.
*/}}
{{- define "url-shortener.auditOn" -}}
{{- $a := .Values.audit | default dict -}}
{{- $ns := .Release.Namespace -}}
{{- if and $a.enabled (not (hasPrefix "ci-" $ns)) (not (hasPrefix "emp-" $ns)) (not (hasSuffix "-test" $ns)) -}}
{{- if not $a.customer -}}
{{- fail "audit.customer is required when audit.enabled: it is customer_id of every usage event, and an install names its own" -}}
{{- end -}}
{{- if not $a.scope -}}
{{- fail "audit.scope is required when audit.enabled: it is metadata.log_name of every record, and must be the scope of the audit writer's AuditLog for this install" -}}
{{- end -}}
{{- if not (include "url-shortener.auditAudience" .) -}}
{{- fail "audit.nats.audience (or events.auth.audience) is required when audit.enabled: the audit connection authenticates with a projected ServiceAccount token for it" -}}
{{- end -}}
{{- if and .Values.prober.enabled (not (include "url-shortener.callsPeerListener" .)) -}}
{{- range $c := list "urls" "redirect" -}}
{{- if eq (include "url-shortener.tlsMode" (dict "root" $ "component" $c)) "off" -}}
{{- fail (printf "audit.enabled with prober.enabled needs the transport on for %s (tls.mode permissive or strict): the prober is never metered, and without an identity its calls cannot be told apart. Turn the prober off, or audit off" $c) -}}
{{- end -}}
{{- end -}}
{{- end -}}
yes
{{- end -}}
{{- end -}}

{{- define "url-shortener.auditAudience" -}}
{{- (.Values.audit.nats | default dict).audience | default .Values.events.auth.audience -}}
{{- end -}}

{{/*
The release's prober account as a component is told it, for audit and for the
link quota: `prober` (the certificate's names) while the transport is on, and
`proberCaller` (the token's) while there is a peer listener. Returns JSON,
empty while the prober is off.
*/}}
{{- define "url-shortener.proberIdentity" -}}
{{- $id := dict -}}
{{- if .Values.prober.enabled -}}
{{- if include "url-shortener.tlsOn" . -}}
{{- $_ := set $id "prober" (dict "namespace" .Release.Namespace "serviceAccount" (include "url-shortener.proberServiceAccountName" .)) -}}
{{- end -}}
{{- if include "url-shortener.peerListener" . -}}
{{- $_ := set $id "proberCaller" (include "url-shortener.ownCaller" (dict "root" . "account" (include "url-shortener.proberServiceAccountName" .)) | fromJson) -}}
{{- end -}}
{{- end -}}
{{- toJson $id -}}
{{- end -}}

{{/*
The `audit` block of `urls` and `redirect`, exactly as their schemas describe
it. Returns JSON, `null` while audit is off.
*/}}
{{- define "url-shortener.auditConfig" -}}
{{- if include "url-shortener.auditOn" . -}}
{{- $a := .Values.audit -}}
{{- $nats := dict "url" ((($a.nats | default dict).url) | default .Values.events.url) "tokenFile" "/var/run/audit/token" -}}
{{- $cfg := dict "enabled" true "nats" $nats "stream" $a.stream "subject" $a.subject "customer" $a.customer "scope" $a.scope -}}
{{- range $key, $identity := include "url-shortener.proberIdentity" . | fromJson -}}{{- $_ := set $cfg $key $identity -}}{{- end -}}
{{- toJson $cfg -}}
{{- else -}}
null
{{- end -}}
{{- end -}}

{{- define "url-shortener.auditTokenVolume" -}}
{{- if include "url-shortener.auditOn" . -}}
- name: audit-token
  projected:
    sources:
      - serviceAccountToken:
          audience: {{ include "url-shortener.auditAudience" . | quote }}
          expirationSeconds: {{ (.Values.audit.nats | default dict).expirationSeconds | default 3600 }}
          path: token
{{- end }}
{{- end -}}

{{- define "url-shortener.auditTokenMount" -}}
{{- if include "url-shortener.auditOn" . -}}
- name: audit-token
  mountPath: /var/run/audit
  readOnly: true
{{- end }}
{{- end -}}
