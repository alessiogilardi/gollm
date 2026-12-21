# Fase 4 · Routing e operatività: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:**
- Routing prevedibile con cooldown e capacità dichiarate.
- Accesso diretto disattivabile.
- Client con nomi.
- Monitoraggio protetto.
- Header per provider senza fughe tramite redirect.
- `/readyz`.
- Cooldown mostrato uguale a quello del router.

**Architecture:**
- **Router:** diventa la fonte unica dei cooldown, con chiave provider + modello e causa, e decide rifiuti e filtri prima di qualsiasi chiamata.
- **Server:** gestisce client, protezione del monitoraggio e `/readyz`.
- **Proxy:** applica gli header e rifiuta i redirect.

**Tech Stack:** Go 1.27.5, libreria standard.

**Spec:** `docs/superpowers/specs/2026-12-21-fase4-routing-operativita-design.md` (prerequisito: fasi 1–3 completate).

## Global Constraints

| Campo | Default | Valori |
|---|---|---|
| `aliases.*.when_all_cooling` | `retry` | `retry`, `refuse` |
| `aliases.*.targets[].unsupported` | `[]` | `images`, `tools` |
| `server.passthrough` | `true` | |
| `server.clients` | assente | nome → `api_key_env` |
| `server.protect_monitoring` | `false` | |
| `providers.*.headers` | assente | mappa nome → valore |

- **Codici di errore:**
  - `no_compatible_target`: 400;
  - `all_targets_cooling`: 429 se tutti per quota, altrimenti 503, sempre con `Retry-After` ≥ 1;
  - `model_not_found`: 404, anche per il passthrough disattivato.
- **Header vietati in `providers.*.headers`:** `Authorization`, `Content-Type`, `Content-Length`, `Host`, `Connection`, `Transfer-Encoding`, `Upgrade`, `Te`, `Trailer`, `Keep-Alive`, `Proxy-Authorization` e `Proxy-Connection`, senza distinzione di maiuscole.
- **Label `client`:** un nome configurato, `_default` oppure `_other` oltre 50 nomi.
- `/stats` e `/metrics` protetti accettano solo la chiave di `server.api_key_env`. `/healthz` e `/readyz` sono sempre liberi.
- Nessun valore di chiave o di header nei messaggi di validazione, nei log o in `/stats`.
- Ramo `fase-4-routing`, commit gitmoji, merge `--no-ff`, revisione `codex exec review --base main`.

## Review Focus

- **Round-robin con `refuse` e un solo target fuori cooldown:** la richiesta va a quel target e l'indice avanza come oggi. Coperto da `TestRefuseRoundRobinPicksAvailable` (task 2).
- **Una richiesta con `tools: []`:** non è una richiesta con tool. Coperto da un caso di `TestCapabilities` (task 3).
- **Due client sulla stessa variabile, o un client con lo stesso valore della chiave del gateway:** config rifiutata senza mostrare valori. Coperto da `TestDuplicateSecretsRejected` (task 4).
- **Un provider che risponde 302 verso un altro host:** nessuna richiesta parte verso l'altro host e il tentativo ha classe `redirect`. Coperto da `TestRedirectNotFollowed` (task 6).
- **Reload durante uno stream che cambia il provider di un alias:** la chiamata in corso finisce sul vecchio e la successiva usa il nuovo. Coperto da `TestProviderSwitchByReload` (task 8).

---

### Task 1: Il router come fonte unica dei cooldown

**Files:**
- Modify: `internal/router/router.go`, `internal/metrics/metrics.go` (`Cooldown`), `internal/server/server.go` (`stats`)
- Test: `internal/router/router_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:

```go
type Key struct{ Provider, Model string }
type Cause string // CauseRateLimit = "rate_limit", CauseError = "error"
func (r *Router) Cooldown(k Key, until time.Time, cause Cause)
func (r *Router) Remaining(k Key) time.Duration
func (r *Router) Cooldowns() map[Key]time.Time // copy, only entries still in the future
func KeyOf(t config.Target) Key
```

- `/stats` aggiunge per target `cooldown_active bool` (`json:"cooldown_active"`) e `cooldown_until *time.Time` (`json:"cooldown_until,omitempty"`), letti dal router: sono il dato autorevole. `last_cooldown_until` resta per compatibilità, con il valore storico delle metriche.

- [ ] **Step 1: Crea il ramo e scrivi i test**

Run: `git switch -c fase-4-routing`

- `TestCooldownKeyIgnoresTargetMetadata`: due `config.Target` con lo stesso provider e modello ma `Unsupported` diverso condividono il cooldown. `Unsupported` si aggiunge nel task 3: in questo task il test usa `KeyOf` su due target uguali e verifica la chiave.
- `TestCooldownsCopy`: modificare la mappa restituita non cambia il router.
- `TestMetricsCooldownNeverShrinks`: `Registry.Cooldown` con una scadenza più breve non sostituisce la precedente.
- `TestStatsCooldownActive` (server): dopo un 429 con `Retry-After: 60`, il target ha `cooldown_active: true` e `cooldown_until` uguale alla scadenza del router, al secondo. La riga `_other` non ha `cooldown_until`.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/router ./internal/metrics ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- La mappa `until` usa `Key` e conserva anche la causa. Aggiorna `proxy` (`cooldown`, `allFailed`) e i test esistenti alla nuova firma.
- `Registry.Cooldown` tiene la scadenza più lunga.
- `stats` calcola `cooldown_active` e `cooldown_until` dai `Cooldowns()` del router; la riga `_other` non li mostra.
- Il router è già creato in `server.New` e passato a `proxy.New`: conserva quella stessa istanza in un campo di `Server`, senza crearne un'altra.
- La dashboard, nella colonna "cooldown fino a", mostra `cooldown_until` (solo cooldown attivi) al posto di `last_cooldown_until`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Key cooldowns by provider and model and show the router's active cooldowns"
```

### Task 2: `when_all_cooling` e alias vincolati

**Files:**
- Modify: `internal/config/config.go` (`Alias.WhenAllCooling`), `internal/router/router.go` (`Plan`, `order`), `internal/proxy/proxy.go` (gestione dell'errore)
- Test: `internal/config/config_test.go`, `internal/router/router_test.go`, `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces:

```go
type CoolingError struct {
	RetryAfter  time.Duration
	RateLimited bool // every target is cooling for a 429
}
func (e *CoolingError) Error() string
```

- `Plan` restituisce `*CoolingError` quando l'alias ha `refuse` e nessun target è disponibile.

- [ ] **Step 1: Scrivi i test**

- Config: default `retry`; un valore sconosciuto è un errore.
- `TestRefuseAllRateLimited` (router): due target in cooldown per 429 a 10 s e 30 s danno `CoolingError{RetryAfter≈10s, RateLimited: true}`.
- `TestRefuseMixed`: un target per 429 e uno per errore danno `RateLimited: false`.
- `TestRefuseRoundRobinPicksAvailable`: con round-robin e un solo target disponibile, `Plan` restituisce solo quello.
- `TestPinnedRefuse`: alias `priority` senza failover, con `refuse` e il primo target in cooldown, dà `CoolingError` e mai il secondo target.
- `TestPinnedRetry`: lo stesso alias con `retry` restituisce il primo target, come oggi.
- `TestAllCoolingResponse` (proxy): con `refuse` e tutti i target per quota, la risposta è 429 con `Retry-After` arrotondato per eccesso, codice `all_targets_cooling`, zero chiamate upstream ed esito `rejected`. Con causa mista la risposta è 503.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/router ./internal/proxy`
Expected: FAIL.

- [ ] **Step 3: Implementa**

In `order`, quando `available` è vuoto e l'alias ha `refuse`, calcola la scadenza minima e se tutte le cause sono `rate_limit`. La precedenza per gli alias vincolati segue la spec: controlla il cooldown del primo target solo con `refuse`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Add when_all_cooling: refuse to answer at once when every target cools down"
```

### Task 3: Passthrough disattivabile e capacità dichiarate

**Files:**
- Modify: `internal/config/config.go` (`Server.Passthrough`, `Target.Unsupported`), `internal/router/router.go` (`Plan` con `Needs`), `internal/proxy/proxy.go` (`parseRequest`: rilevazione)
- Test: `internal/config/config_test.go`, `internal/router/router_test.go`, `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces:
  - `config.Server.Passthrough *bool` con tag `yaml:"passthrough"`, e `func (s Server) PassthroughEnabled() bool` (nil = vero);
  - `config.Target.Unsupported []string` con tag `yaml:"unsupported"`;
  - `type Needs struct{ Images, Tools bool }`;
  - `func (r *Router) Plan(c *config.Config, model string, needs Needs) (Plan, error)`;
  - `var ErrNoCompatibleTarget = errors.New("no target supports this request")`;
  - nel proxy, `func detectNeeds(fields map[string]json.RawMessage) router.Needs`, chiamata solo se `config.Alias.DeclaresUnsupported()` è vero.

- [ ] **Step 1: Scrivi i test**

- Config: un valore di `unsupported` diverso da `images` e `tools` è un errore.
- `TestPassthroughDisabled`: con `server: {passthrough: false}`, `p/real` dà 404 `model_not_found` e zero chiamate.
- `TestCapabilities` (proxy, tabella su `detectNeeds`):

| Corpo | Images | Tools |
|---|---|---|
| `{"tools":[{"type":"function"}]}` | false | true |
| `{"tools":[]}` | false | false |
| `{"messages":[{"content":[{"type":"image_url","image_url":{"url":"x"}}]}]}` | true | false |
| `{"messages":[{"content":"image_url"}]}` | false | false |
| `{"messages":[{"content":[{"type":"text","text":"\"image_url\""}]}]}` | false | false |

- `TestIncompatibleTargetSkipped` (router): alias con failover, il primo target `unsupported: [images]`; con `Needs{Images: true}` il piano contiene solo il secondo.
- `TestNoCompatibleTarget` (proxy): tutti i target incompatibili danno 400 `no_compatible_target`, zero chiamate ed esito `rejected`.
- `TestPinnedIncompatible` (router): un alias vincolato con il primo target incompatibile restituisce `ErrNoCompatibleTarget`, non il secondo.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/router ./internal/proxy`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- `detectNeeds` decodifica `messages` in `[]struct{ Content json.RawMessage }` e, per i contenuti che iniziano con `[`, in `[]struct{ Type string }`.
- Il filtro dei target avviene in `order` prima del cooldown.
- Il chiamante di produzione in `Chat` passa a `Plan` il risultato di `detectNeeds`, oppure `router.Needs{}` se l'alias non dichiara capacità. Solo i test esistenti del router usano `router.Needs{}`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Add server.passthrough and declared unsupported capabilities per target"
```

### Task 4: Client con nomi

**Files:**
- Modify: `internal/config/config.go` (`Server.Clients`), `internal/server/server.go` (`auth`, `Reload`), `internal/metrics/request.go` (label `client`)
- Test: `internal/config/config_test.go`, `internal/server/server_test.go`, `internal/metrics/metrics_test.go`

**Interfaces:**
- Produces:
  - `config.Server.Clients map[string]string` con tag `yaml:"clients"` (nome → variabile);
  - `func (s *Server) clientFor(key string, cfg *config.Config) (name string, ok bool)`;
  - `gollm_client_requests_total` con label `alias`, `client` e `outcome`.

- [ ] **Step 1: Scrivi i test**

- Config: un nome vuoto o contenente `/` è un errore, e lo sono due client con la stessa variabile (`clients: {a: K, b: K}`).
- `TestDuplicateSecretsRejected` (server):
  - due client con lo stesso valore, o un client con il valore di `server.api_key_env`, fanno fallire `New` e `Reload`;
  - il messaggio nomina le variabili, mai i valori;
  - dopo un reload fallito resta la config precedente.
- `TestClientNames`:
  - con `api_key_env: GW` e `clients: {app1: K1}`, la chiave K1 dà richieste con `client: app1` e `gollm_client_requests_total{alias="x",client="app1",...}`;
  - la chiave GW dà `client` vuoto nella richiesta e label `_default`; senza alcuna chiave configurata vale lo stesso;
  - una chiave sconosciuta dà 401.
- `TestEmptyClientKeyFails`: una variabile di client vuota è un errore all'avvio.
- `TestClientCardinality` (metrics): oltre 50 nomi diversi, le serie usano `_other`.
- `TestClientsInStats` (server): `/stats` ha `clients`, con un elemento per nome (`_default` compreso) che riporta richieste per esito e token. La dashboard ha una sezione "Applicazioni" (`id="clients"`) con gli stessi dati.
- Aggiorna in `TestPassthroughLabel` della fase 2 la riga attesa: `gollm_client_requests_total{alias="_passthrough",client="_default",outcome="upstream_error"} 1`.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/server ./internal/metrics`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- **Autenticazione:** `auth` confronta la chiave con tutte le chiavi configurate, ciascuna con `subtle.ConstantTimeCompare`, senza uscire al primo successo, e scrive il nome del client nella richiesta.
- **Controlli all'avvio e al reload:** `Reload` verifica le variabili vuote e i duplicati.
- **Retrocompatibilità:** senza `server.api_key_env` né `clients`, l'accesso resta libero come oggi; la richiesta ha `client` vuoto e la label è `_default`.
- **Aggregati:** il registro tiene per client (label limitata come sopra) richieste per esito e token, esposti in `/stats` come `clients` e nella sezione "Applicazioni" della dashboard.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Name clients by their keys and count requests per client"
```

### Task 5: Monitoraggio protetto (F9)

**Files:**
- Modify: `internal/config/config.go` (`Server.ProtectMonitoring`, `validate`), `internal/server/server.go` (`Handler`), `internal/server/web/index.html`
- Test: `internal/config/config_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:
  - `config.Server.ProtectMonitoring bool` con tag `yaml:"protect_monitoring"`;
  - `func (s *Server) monitoring(next http.HandlerFunc) http.HandlerFunc`.

- [ ] **Step 1: Scrivi i test**

- Config: `protect_monitoring: true` senza `api_key_env` è un errore.
- `TestMonitoringProtected`:
  - senza chiave, `/stats` e `/metrics` danno 401;
  - con la chiave di un client danno 401;
  - con la chiave del gateway danno 200;
  - `/` e `/healthz` danno 200 senza chiave, e `/` non contiene dati di `/stats`. Il controllo su `/readyz` si aggiunge a questo test nel task 7, quando l'endpoint esiste.
- `TestMonitoringOpenByDefault`: senza l'opzione, tutto come oggi.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- `monitoring` confronta, a tempo costante, solo con la chiave di `server.api_key_env`.
- **Dashboard:**
  - su un 401 da `stats` mostra un `<form>` con `<input type="password">` e un pulsante "Accedi", e smette di interrogare;
  - all'invio salva la chiave in `sessionStorage` sotto `gollmd-key` e la invia come `Authorization: Bearer`;
  - su un nuovo 401 cancella la chiave e mostra di nuovo il form;
  - testi in italiano.

- [ ] **Step 4: Verifica manuale e commit**

Run: `make build`, poi avvia `gollmd` con `protect_monitoring: true` e `GOLLMD_API_KEY` impostata, e apri la dashboard.
Expected: il form compare, la chiave giusta mostra i dati e quella sbagliata riporta al form. Chiudi il processo avviato.

```bash
git add internal
git commit -m "🔒️ Add server.protect_monitoring for /stats and /metrics with a dashboard login"
```

### Task 6: Header per provider e redirect (F8)

**Files:**
- Modify: `internal/config/config.go` (`Provider.Headers`, `validate`), `internal/proxy/proxy.go` (`New`, `send`)
- Test: `internal/config/config_test.go`, `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces: `config.Provider.Headers map[string]string` con tag `yaml:"headers"`, e la classe di tentativo `redirect`.

- [ ] **Step 1: Scrivi i test**

- Config:
  - ogni header vietato, anche in minuscolo, è un errore che nomina l'header ma non il valore;
  - un nome non valido come token HTTP è un errore.
- `TestProviderHeaders` (proxy): `p0` con `headers: {X-Title: gollm}` riceve l'header; `p1` nello stesso alias no.
- `TestForbiddenHeaderOnReload` (server): un reload con un header vietato fallisce e lascia attiva la config precedente, che continua a inviare i suoi header.
- `TestRedirectNotFollowed`:
  - `p0` risponde 302 con `Location` verso un secondo server di test;
  - il secondo server registra zero richieste;
  - il tentativo ha classe `redirect`;
  - con failover, `p1` risponde.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/proxy`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- In `proxy.New`: `CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`.
- In `send`:
  - gli stati 300–399 sono fallimenti riprovabili con classe `redirect`;
  - in `Proxy.cooldown`, il caso del cooldown di errore include anche `300 <= status < 400`;
  - gli header del provider si impostano prima di `Content-Type` e `Authorization`, che quindi prevalgono sempre.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/config ./internal/proxy`
Expected: PASS.

```bash
git add internal/config internal/proxy
git commit -m "✨ Add static per-provider headers and never follow upstream redirects"
```

### Task 7: `/readyz` (F11)

**Files:**
- Modify: `internal/server/server.go`
- Test: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `Router.Remaining(Key)` (task 1).
- Produces: `GET /readyz`.

- [ ] **Step 1: Scrivi i test**

- `TestReadyz`:
  - con tutte le chiavi presenti risponde 200 `{"status":"ready"}`;
  - con la chiave dell'unico target di `fast` assente risponde 503 `{"status":"not_ready","aliases":["fast"]}`;
  - con due target, uno senza chiave e uno utilizzabile, risponde 200;
  - con `cooldown: {error: 100ms}` e un 503 dall'unico target risponde 503; dopo 150 ms risponde 200, senza nuove richieste. Il test usa il tempo reale, perché l'orologio del router non è accessibile dal pacchetto `server`.
- La risposta non contiene nomi di provider, modelli o variabili.

- [ ] **Step 2: Verifica che falliscano, implementa e verifica**

Run: `go test ./internal/server -run Readyz` → FAIL. Implementa, aggiungi a `TestMonitoringProtected` l'attesa di `/readyz` libero, poi `go test ./internal/server` → PASS.

- [ ] **Step 3: Commit**

```bash
git add internal/server
git commit -m "✨ Add /readyz based on keys and cooldowns"
```

### Task 8: Errori con ID, cambio provider, documentazione e merge

**Files:**
- Modify: `internal/proxy/proxy.go` (`WriteError` nel percorso di chat), `README.md`, `examples/gollmd.yaml`
- Test: `internal/proxy/proxy_test.go`, `internal/server/server_test.go`

- [ ] **Step 1: Scrivi i test**

- `TestGatewayErrorsCarryRequestID` (server, tabella): i messaggi di tutti gli errori generati dal gateway su `/v1/chat/completions` terminano con `(request <ID>)`, con lo stesso ID di `X-Request-ID`. I casi sono `invalid_api_key`, `bad_json`, `missing_model`, `body_too_large`, `model_not_found`, `model_too_long`, `body_timeout`, `gateway_busy`, `no_compatible_target`, `all_targets_cooling` e `all_targets_failed`.
  - `all_targets_failed` contiene ancora l'elenco `provider/modello: causa`;
  - `all_targets_failed` contiene ancora l'elenco `provider/modello: causa`.
- `TestProviderSwitchByReload` (server): durante uno stream verso `p1`, un reload sposta l'alias su `p2`. Lo stream finisce intero da `p1` e la richiesta successiva arriva a `p2`.
- `TestExampleConfigsLoad`: `examples/gollmd.yaml` e tutte le config nei test esistenti continuano a passare `config.Parse`. Per l'esempio basta `config.Load("../../examples/gollmd.yaml")`.

- [ ] **Step 2: Implementa e verifica**

In `proxy.WriteError`, se l'header `X-Request-ID` della risposta è già impostato (lo fa `track` della fase 2 prima di ogni altro handler), aggiungi `" (request <ID>)"` al messaggio. Così ogni errore della catena, compresi quelli del server, porta l'ID senza cambiare le firme. Poi esegui `go test -race ./...`.
Expected: PASS.

- [ ] **Step 3: README ed esempio**

- La tabella dei campi aggiunge tutti i campi della fase.
- La sezione "Strategia e failover" aggiunge `when_all_cooling`, la precedenza per gli alias vincolati e le capacità.
- La sezione "Sicurezza" aggiunge `protect_monitoring`, i client e la nota sui redirect.
- Gli endpoint aggiungono `/readyz`.
- L'esempio aggiunge, commentati, un client, gli header di OpenRouter (`HTTP-Referer`, `X-Title`) e `unsupported`.

- [ ] **Step 4: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add internal README.md examples/gollmd.yaml
git commit -m "📝 Document routing, clients, monitoring protection and readiness"
```

Se il commit include anche la modifica ai messaggi d'errore, separala in un commit `✨` precedente.

- [ ] **Step 5: Misure**

- `memtest` con prompt da 4096 e 204800 byte prima (su `main`) e dopo (sul ramo), senza `incomplete stream` e con picchi entro +2 MiB.
- `loadtest -clients 10 -poll-stats 1s` dopo aver riempito il registro con 200 richieste, con `rps` entro il 5% della misura di fase 3.

Aggiungi le righe a `docs/misure/baseline.md` e committale con la documentazione.

- [ ] **Step 6: Revisione Codex e merge**

Run: `codex exec review --base main`. Correggi i rilievi fondati e riporta all'utente quelli corretti e quelli respinti.

```bash
git switch main
git merge --no-ff fase-4-routing -m "🔀 Merge phase 4: routing and operations"
```
