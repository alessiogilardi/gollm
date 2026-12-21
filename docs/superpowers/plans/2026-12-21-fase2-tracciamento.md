# Fase 2 · Tracciamento minimo: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ogni richiesta di chat ha un ID, un esito finale e i propri tentativi, consultabili in `/stats`, nella dashboard, in Prometheus e in una riga di log opzionale. I consumi distinguono il noto dall'ignoto.

**Architecture:**
- `metrics` ospita il modello `Request` e il registro delle richieste.
- Un middleware del server crea la richiesta prima dell'autenticazione e la passa nel contesto.
- Il proxy vi aggiunge tentativi ed esito. Alla fine il middleware la registra e, se richiesto, la scrive nel log.

**Tech Stack:** Go 1.27.5, libreria standard (`crypto/rand`, `log/slog`, `context`).

**Spec:** `docs/superpowers/specs/2026-12-21-fase2-tracciamento-design.md` (prerequisito: fase 1 completata).

## Global Constraints

- Esiti, esatti: `success`, `rejected`, `upstream_error`, `timeout`, `canceled`, `interrupted`.
- Classi, esatte: `rate_limited`, `http_4xx`, `http_5xx`, `redirect`, `timeout_header`, `timeout_first_data`, `timeout_idle`, `network`, `missing_key`, `stream_interrupted`, `stream_error`, `canceled`. La classe `redirect` si definisce qui e si usa in fase 4.
- Label `alias`: un alias configurato, `_passthrough`, `_none`, oppure `_other` oltre 200 valori.
- Registri limitati: 100 richieste recenti e 100 campioni per durata totale e primo byte.
- I campi esistenti di `/stats` e il significato di `gollm_requests_total`, `gollm_errors_total` e degli altri restano identici.
- Nessun ID nelle label Prometheus. Nessun prompt, risposta, header arbitrario o corpo d'errore upstream in log e metriche.
- Ramo `fase-2-tracciamento`, commit gitmoji, merge `--no-ff`, revisione `codex exec review --base main`.

## Review Focus

- **Il client chiude durante l'inoltro e la scrittura fallisce:** l'esito è `canceled`, non `success`, anche se lo stato era 200. Coperto da `TestCanceledDuringRelay` (task 3).
- **Un panic `http.ErrAbortHandler` per stream interrotto:** la richiesta va comunque registrata una sola volta, con esito `interrupted`. Coperto da `TestInterruptedIsFinishedOnce` (task 4).
- **Una richiesta passthrough verso un provider con 429:** alias `_passthrough` e nessun failover. Coperto da `TestPassthroughLabel` (task 5).
- **`/stats` letto mentre 50 richieste finiscono:** nessuna race e nessun dato condiviso fuori dal lock. Coperto da `go test -race` con `TestStatsUnderLoad` (task 6).
- **Un alias rimosso con un reload:** i suoi contatori restano, e il nuovo alias ottiene la sua label. Coperto da `TestAliasLabelsSurviveReload` (task 5).

---

### Task 1: Modello e registro delle richieste

**Files:**
- Create: `internal/metrics/request.go`
- Modify: `internal/metrics/metrics.go` (`Attempt`, `Registry`, `Snapshot`, `Record`)
- Test: `internal/metrics/request_test.go`

**Interfaces:**
- Produces:

```go
type Outcome string // the six constants OutcomeSuccess … OutcomeInterrupted

type Request struct {
	ID               string        `json:"id"`
	Time             time.Time     `json:"time"`
	Alias            string        `json:"alias,omitempty"`
	Client           string        `json:"client,omitempty"`
	Stream           bool          `json:"stream"`
	Outcome          Outcome       `json:"outcome"`
	Reason           string        `json:"reason,omitempty"` // error code of a local rejection, e.g. model_not_found
	Status           int           `json:"status"`
	Duration         time.Duration `json:"-"`
	DurationMS       int64         `json:"duration_ms"`
	FirstByte        time.Duration `json:"-"`             // 0: no byte written to the client
	FirstByteMS      *int64        `json:"first_byte_ms"` // nil: no byte written to the client
	PromptTokens     int64         `json:"prompt_tokens"`
	CompletionTokens int64         `json:"completion_tokens"`
	UsagePartial     bool          `json:"usage_partial"`
	Attempts         []Attempt     `json:"attempts"`
}

func NewID() string                                    // 16 hex chars from crypto/rand
func (r *Registry) Begin(now time.Time) *Request       // ID, Time; inflight++
func (r *Registry) Finish(req *Request, now time.Time) // inflight--; outcomes; samples; ring
func (r *Registry) FailoverStarted(alias string)       // called when attempt 2 starts
func WithRequest(ctx context.Context, req *Request) context.Context
func RequestFrom(ctx context.Context) *Request         // nil if absent
```

- `Attempt` aggiunge:
  - `Seq int` (`json:"seq"`);
  - `UpstreamID string` (`json:"upstream_id,omitempty"`);
  - `Class string` (`json:"class,omitempty"`);
  - `PromptKnown bool` e `CompletionKnown bool` (`json:"prompt_known"`, `json:"completion_known"`);
  - `UsageState string` (`json:"usage"`): `reported`, `partial` o `missing`, impostato dal proxy (task 3) dal risultato del parser. Un oggetto `usage: {}` è `partial`, non `missing`, quindi lo stato non si deduce dai soli due booleani.
- `Snapshot` aggiunge:
  - `Service Service` (`json:"service"`);
  - `Requests []Request` (`json:"requests"`);
  - `EvictedRequests int64` (`json:"evicted_requests"`).
- I nuovi tipi:

```go
type Coverage struct{ Reported, Total int64 } // json:"reported","total"
type Service struct {
	Inflight       int64             `json:"inflight"`
	Outcomes       map[Outcome]int64 `json:"outcomes"`
	Failovers      int64             `json:"failovers"`
	P95TotalMS     float64           `json:"p95_total_ms"`
	P95FirstByteMS float64           `json:"p95_first_byte_ms"`
	Window         int               `json:"window"`
	Coverage       map[string]Coverage `json:"usage_coverage"` // keys "json", "sse"
}
```

- [ ] **Step 1: Crea il ramo**

Run: `git switch -c fase-2-tracciamento`

- [ ] **Step 2: Scrivi i test**

- `TestBeginFinish`: `Begin` dà un ID di 16 caratteri esadecimali, diverso a ogni chiamata, e `Service.Inflight == 1`. Dopo `Finish`, `Inflight == 0`, `Outcomes["success"] == 1` e `Requests[0].ID` è lo stesso.
- `TestFailoverCounted`: dopo `FailoverStarted("x")`, e prima di `Finish`, `Service.Failovers == 1`. `Finish` non cambia il conteggio.
- `TestRequestRingBounded`: 150 richieste concluse lasciano 100 elementi in `Requests` ed `EvictedRequests == 50`.
- `TestCoverage`: tentativi 2xx senza errore, con `Stream` falso e uno solo con `UsageState == "reported"`, danno `Coverage["json"] == {1, 2}`. Non contano né un tentativo 429 né un 2xx con `Class == "canceled"`.
- `TestFirstByteAbsent`: con `FirstByte == 0` la richiesta registrata ha `FirstByteMS == nil` e non entra nei campioni del primo byte.

- [ ] **Step 3: Verifica che falliscano**

Run: `go test ./internal/metrics`
Expected: FAIL, simboli mancanti.

- [ ] **Step 4: Implementa**

- `Finish` calcola `Duration = now - Time`, `DurationMS` e `FirstByteMS`, poi sotto lock aggiorna esiti, failover e campioni (ring da 100, percentile con `stats` esistente) e copia la richiesta nel ring.
- Le slice copiate in `Snapshot` sono nuove: nessun dato condiviso con il chiamante.
- `Record` aggiorna la copertura quando `200 <= Status < 300 && Error == "" && Class != "canceled"`.
- La chiave del contesto è un tipo non esportato.

- [ ] **Step 5: Verifica e commit**

Run: `go test -race ./internal/metrics`
Expected: PASS.

```bash
git add internal/metrics
git commit -m "✨ Model logical requests with outcomes, failovers and usage coverage"
```

### Task 2: Usage noto e ignoto

**Files:**
- Modify: `internal/proxy/usage.go`
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces: `func (t *tailBuffer) usage() (u usageResult)` con `type usageResult struct{ Prompt, Completion int64; PromptKnown, CompletionKnown, Found bool }`, e `func (u usageResult) state() string`: `reported` se entrambi noti, `partial` se uno solo oppure `Found` senza campi, `missing` se non `Found`.

- [ ] **Step 1: Scrivi il test di tabella `TestUsageKnown`**

Ogni riga si prova in due forme: corpo JSON completo (`{"choices":[],<usage>}`) e ultimo evento SSE (`data: {"choices":[],<usage>}\n\ndata: [DONE]\n\n`).

| Usage | prompt, completion | stato |
|---|---|---|
| `"usage":{"prompt_tokens":3,"completion_tokens":5}` | 3, 5 | `reported` |
| `"usage":{"prompt_tokens":0,"completion_tokens":0}` | 0, 0 | `reported` |
| `"usage":{"prompt_tokens":4}` | 4, 0 | `partial` |
| `"usage":{}` | 0, 0 | `partial` |
| `"usage":null` | 0, 0 | `missing` |
| nessun usage | 0, 0 | `missing` |
| usage diviso fra due `add` | 3, 5 | `reported` |
| usage seguito da 40 KiB di eventi senza usage (fuori dalla coda) | 0, 0 | `missing` |

- [ ] **Step 2: Verifica che fallisca**

Run: `go test ./internal/proxy -run TestUsageKnown`
Expected: FAIL per il numero di valori restituiti.

- [ ] **Step 3: Implementa**

Decodifica in una struct con `*int64` per i due campi. Un campo è noto se non è nil. `null` fa proseguire la ricerca all'indietro, come oggi; un oggetto, anche vuoto, la ferma con `Found = true`. Aggiorna l'unico chiamante, `relay`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "✨ Tell reported token counts apart from missing ones"
```

### Task 3: Tentativi ed esiti nel proxy

**Files:**
- Modify: `internal/proxy/proxy.go` (`Chat`, `send`, `relay`, `allFailed`, `failure`)
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Consumes: `metrics.RequestFrom`, `metrics.Request`, i campi nuovi di `Attempt` (task 1) e `tailBuffer.usage` (task 2).
- Produces:
  - `failure.upstreamID string` e `failure.class string`;
  - l'header di risposta `X-Upstream-Request-ID`. Il proxy non copia più `X-Request-Id` dal provider.

- [ ] **Step 1: Prepara gli helper di test**

Modifica `start` perché ogni richiesta del test porti una `metrics.Request` creata con `g.reg.Begin` e conclusa con `defer g.reg.Finish(rec, time.Now())` prima di `p.Chat`. Il `defer` gira anche durante il panic `http.ErrAbortHandler` di uno stream interrotto, quindi la richiesta viene sempre registrata. I test esistenti non cambiano.

- [ ] **Step 2: Scrivi i test**

| Test | Scenario | Atteso in `g.reg.Snapshot().Requests[0]` |
|---|---|---|
| `TestGuideCase` | 429 (`X-Request-Id: up-1`) poi 200 (`X-Request-Id: up-2`) | `success`, 2 tentativi con `Seq` 1 e 2, classi `rate_limited` e vuota, `UpstreamID` `up-1` e `up-2`; header di risposta `X-Upstream-Request-ID: up-2`; `Service.Failovers == 1` |
| `TestUnknownModelRejected` | `{"model":"nope"}` | `rejected`, `Status == 404`, `Reason == "model_not_found"`, zero tentativi, `Alias == ""` (la label `_none` arriva nel task 5) |
| `TestAllTimeoutsOutcome` | header oltre il timeout su due target | `timeout`, `Status == 504` |
| `TestCanceledDuringRelay` | il client chiude dopo il primo blocco | `canceled`; ultimo tentativo con classe `canceled` |
| `TestInterruptedOutcome` | `die("data: a\n\n")` | `interrupted`; classe `stream_interrupted` |
| `TestStreamErrorOutcome` | come `TestStreamErrorIsRecorded` della fase 1 | `interrupted`; classe `stream_error` |
| `TestUsagePartialRequest` | `first_data` scaduto sul primo target, 200 con usage completo sul secondo | `UsagePartial == true` |
| `TestUsageCompleteRequest` | 429 poi 200 con usage completo | `UsagePartial == false`, token del secondo tentativo |
| `TestNoUpstreamIDOnGatewayError` | tutti i target 429 | header `X-Upstream-Request-ID` assente |

- [ ] **Step 3: Verifica che falliscano**

Run: `go test ./internal/proxy`
Expected: FAIL sui test nuovi.

- [ ] **Step 4: Implementa**

**Richiesta e campi di base:**
- `Chat` legge `rec := metrics.RequestFrom(r.Context())`; se è nil ne usa una locale non registrata. Il nome `rec` è fisso: `req` resta la richiesta decodificata (`request`, con `fields`), che la fase 3 modifica.
- Imposta `Stream` e, dopo il router, `Alias`: `plan.Alias`, oppure `_passthrough` se vuoto.
- Ogni chiamata a `WriteError` nel percorso di chat imposta `rec.Status`, `rec.Outcome` e, per i rifiuti locali, `rec.Reason` con il `code` dell'errore.

**Tentativi:**
- `send` legge `res.Header.Get("X-Request-Id")` prima di chiudere una risposta di errore. Conserva in `failure.status` lo stato ricevuto anche per i fallimenti dopo gli header (timeout del primo dato, connessione persa, `no data before end`). Imposta la classe:

| Condizione | Classe |
|---|---|
| 429 | `rate_limited` |
| altri 4xx | `http_4xx` |
| 5xx | `http_5xx` |
| timeout degli header | `timeout_header` |
| timeout del primo dato | `timeout_first_data` |
| chiave mancante | `missing_key` |
| altro | `network` |

- Un helper `addAttempt(rec *metrics.Request, a metrics.Attempt)`:
  - assegna `Seq` e calcola `a.LatencyMS` (oggi lo fa solo `Record`, sulla sua copia);
  - chiama `p.metrics.Record` come oggi per i contatori esistenti;
  - aggiunge una copia a `rec.Attempts`.
- Quando parte il secondo tentativo, `Chat` chiama `p.metrics.FailoverStarted(rec.Alias)`.
- Gli annullamenti durante `send` si aggiungono solo a `req.Attempts`, con classe `canceled`, senza `Record`.

**Inoltro (`relay`):**
- Una scrittura fallita o un contesto annullato danno esito `canceled` e classe `canceled`.
- Gli errori upstream danno `interrupted`, con classe `stream_interrupted`, `timeout_idle` o `stream_error`.
- Altrimenti l'esito è `success` se lo stato è < 400, `upstream_error` se è un 4xx non riprovabile inoltrato.

**Consumi:** somma solo i token noti in `rec`. `UsagePartial` è vero se non è `reported` un tentativo con stato 2xx o con classe `timeout_first_data`, `timeout_idle` o `canceled` dopo una risposta 2xx.

**Esito di `allFailed`:** `timeout` se tutti i fallimenti sono timeout, altrimenti `upstream_error`.

- [ ] **Step 5: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS, compresi i test esistenti.

```bash
git add internal/proxy
git commit -m "✨ Attach attempts, outcome and upstream IDs to each logical request" -m "Behaviour change: the provider's request ID moves from X-Request-Id to X-Upstream-Request-ID."
```

### Task 4: Middleware del server e ID nella risposta

**Files:**
- Modify: `internal/server/server.go` (`Handler`, `auth`, nuovo `track`)
- Test: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `Registry.Begin`, `Registry.Finish`, `metrics.WithRequest` (task 1).
- Produces: `func (s *Server) track(next http.HandlerFunc) http.HandlerFunc` e l'header `X-Request-ID` su ogni risposta di `POST /v1/chat/completions`.

- [ ] **Step 1: Scrivi i test**

- `TestRequestIDHeader`: risposta riuscita, 404 per modello sconosciuto e 401 per chiave errata hanno tutte `X-Request-ID` di 16 caratteri esadecimali, uguale a `Requests[0].ID` di `/stats`.
- `TestAuthRejectionTracked`: con chiave errata, `/stats` ha `service.outcomes.rejected == 1`, `requests[0].status == 401` e nessun tentativo.
- `TestInterruptedIsFinishedOnce`: con un upstream che muore dopo il primo blocco, `/stats` ha esattamente una richiesta, con esito `interrupted`, e `service.inflight == 0`.
- `TestModelsNotTracked`: `GET /v1/models` non aggiunge richieste.
- `TestFirstByteOnAnyBody`: una risposta riuscita, un 404 del gateway e un 401 hanno `first_byte_ms` non nullo. Un client che si disconnette prima di ogni scrittura lascia `first_byte_ms` nullo.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- In `Handler`: `mux.HandleFunc("POST /v1/chat/completions", s.track(s.auth(s.proxy.Chat)))`.
- `track` chiama `Begin`, scrive l'header e passa il contesto con la richiesta.
- Avvolge `w` in un `ResponseWriter` che registra in `FirstByte` l'istante della prima `Write` con almeno un byte, da qualunque fonte (inoltro o errore del gateway). Il wrapper espone `Unwrap() http.ResponseWriter`, così `http.NewResponseController` continua a trovare `Flush` e `SetReadDeadline`.
- In un `defer` con `recover`:
  - se l'esito è vuoto, lo deduce: `canceled` se il contesto è annullato, altrimenti `success`;
  - chiama `Finish`;
  - rilancia il valore recuperato, se c'era.
- `auth`, quando rifiuta, imposta `rejected` e 401 sulla richiesta del contesto, se presente.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/server ./internal/proxy`
Expected: PASS.

```bash
git add internal/server
git commit -m "✨ Track every chat request from before authentication and return X-Request-ID"
```

### Task 5: Metriche Prometheus nuove

**Files:**
- Modify: `internal/metrics/metrics.go` (`WritePrometheus`), `internal/metrics/request.go`
- Test: `internal/metrics/metrics_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:
  - le famiglie `gollm_client_requests_total{alias,outcome}`, `gollm_failovers_total{alias}`, `gollm_inflight_requests` e `gollm_usage_coverage_ratio{stream}`;
  - `const (aliasPassthrough = "_passthrough"; aliasNone = "_none"; maxAliases = 200)`.

- [ ] **Step 1: Scrivi i test**

- In `TestPrometheus`, che registra solo un 429: le famiglie `gollm_client_requests_total`, `gollm_failovers_total` e `gollm_inflight_requests` compaiono con `# HELP` e `# TYPE`; `gollm_usage_coverage_ratio` non compare, perché il denominatore è 0.
- `TestPrometheusCoverage`: un tentativo 2xx `reported` in JSON dà `gollm_usage_coverage_ratio{stream="json"} 1`.
- `TestAliasCardinalityIsBounded`: 250 alias diversi danno al massimo 201 valori di label, `_other` compreso.
- `TestPassthroughLabel` (server): `p/real` con 429 dà `gollm_client_requests_total{alias="_passthrough",outcome="upstream_error"} 1`.
- `TestAliasLabelsSurviveReload` (server): dopo una richiesta su `a`, reload con alias `b` e una richiesta su `b`, entrambe le serie compaiono.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/metrics ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- Contatori per alias in una mappa limitata a `maxAliases`; un alias vuoto in `Finish` diventa `_none`.
- Serie in ordine alfabetico, con l'escape delle label esistente.
- `gollm_requests_total` resta invariata: aggiorna il suo testo di `HELP` solo se serve chiarezza, senza cambiarne il valore.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/metrics ./internal/server`
Expected: PASS.

```bash
git add internal/metrics internal/server
git commit -m "✨ Export client requests, failovers, inflight and usage coverage to Prometheus"
```

### Task 6: `/stats` e prova di contesa

**Files:**
- Modify: `internal/server/server.go` (`stats`)
- Test: `internal/server/server_test.go`

**Interfaces:**
- Consumes: `Snapshot.Service`, `Snapshot.Requests`, `Snapshot.EvictedRequests` (task 1). Sono già nel JSON tramite l'embedding di `metrics.Snapshot`, quindi `stats` non cambia se non per i test.

- [ ] **Step 1: Scrivi i test**

- `TestStatsKeepsOldFields`: decodifica `/stats` in `map[string]any` e verifica che `uptime_seconds`, `providers`, `targets`, `recent` e `rate_limits` esistano con lo stesso tipo di prima.
- `TestStatsUnderLoad`: 50 goroutine fanno 20 richieste ciascuna mentre altre 5 leggono `/stats` e `/metrics` in ciclo. Con `-race`, nessuna race; alla fine `service.inflight == 0` e la somma degli esiti è 1000.

- [ ] **Step 2: Verifica**

Run: `go test -race ./internal/server -run 'Stats'`
Expected: PASS. Se fallisce per contesa, sposta ordinamenti e percentili fuori dal lock in `Snapshot`, copiando sotto lock solo i dati necessari.

- [ ] **Step 3: Commit**

```bash
git add internal/server internal/metrics
git commit -m "✅ Pin the /stats contract and test it under concurrent load"
```

### Task 7: Log per richiesta (F10)

**Files:**
- Modify: `cmd/gollmd/main.go` (flag), `internal/server/server.go`
- Test: `cmd/gollmd/main_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:
  - `func (s *Server) SetAccessLog(l *slog.Logger)` (nil = spento), chiamato da `track` dopo `Finish`;
  - il flag `--access-log`.

- [ ] **Step 1: Scrivi i test**

- `TestAccessLogLine` (server): con un logger su `bytes.Buffer` in formato JSON e il caso guida, il buffer contiene una sola riga con `"msg":"request"`, gli attributi `id`, `alias`, `client`, `outcome`, `status`, `duration_ms`, `first_byte_ms` e `attempts` (2), e `attempt.1.class` uguale a `rate_limited`. Nessuna occorrenza del contenuto del prompt.
- `TestAccessLogOff` (server): senza `SetAccessLog` il buffer resta vuoto.
- In `TestExitCodes` (main): `--access-log` è accettato.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/server ./cmd/gollmd`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- Gli attributi di tentativo sono gruppi `slog.Group("attempt.N", "provider", …, "model", …, "status", …, "class", …, "upstream_id", …)`: l'ID del provider dei tentativi falliti si recupera dal log, come chiede la spec.
- In `main`, il flag booleano passa il logger di stderr a `SetAccessLog`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/server ./cmd/gollmd`
Expected: PASS.

```bash
git add cmd/gollmd internal/server
git commit -m "✨ Add --access-log with one line per logical request"
```

### Task 8: Dashboard

**Files:**
- Modify: `internal/server/web/index.html`
- Test: `internal/server/server_test.go`

- [ ] **Step 1: Test di presenza**

`TestDashboardSections`: `GET /` contiene `id="service"` e `id="requests"`, e nessuna assegnazione a `innerHTML` (espressione regolare `\.innerHTML\s*=`). Il commento esistente che nomina `innerHTML` resta lecito.

- [ ] **Step 2: Implementa**

- **Sezione "Servizio"** in cima: richieste attive, esiti, failover, p95 totale e del primo byte, copertura token JSON/SSE ("n.d." con totale 0), finestra dei campioni e uptime.
- **"Richieste recenti":** una riga per richiesta (ora, ID abbreviato a 8 caratteri, alias, esito, stato, durata, primo byte, token con "parziale" se `usage_partial`), con un `<details>` che elenca i tentativi.
- Classe CSS `cut` per `interrupted`, distinta da `bad`. "429 recenti" resta. Tutto il testo è in italiano e passa per `textContent`.

- [ ] **Step 3: Verifica manuale**

Run: `make build && ./dist/gollmd --config examples/gollmd.yaml`, poi apri `http://127.0.0.1:8080/` e invia richieste verso un alias senza chiavi.
Expected: le sezioni si aggiornano; una richiesta fallita mostra i tentativi espansi. Dopo, chiudi il processo avviato.

- [ ] **Step 4: Commit**

```bash
git add internal/server/web/index.html internal/server/server_test.go
git commit -m "💄 Show the service summary and expandable requests in the dashboard"
```

Se il commit cambia anche il comportamento della pagina, usa `✨`.

### Task 9: Documentazione, misure e merge

**Files:**
- Modify: `README.md`, `docs/misure/baseline.md`

- [ ] **Step 1: README**

- Endpoint: header `X-Request-ID` e `X-Upstream-Request-ID`, con il cambio di comportamento.
- "Cosa contano le metriche": distinzione fra richiesta e tentativo, con le nuove metriche.
- Il flag `--access-log`.
- I nuovi campi di `/stats`.

- [ ] **Step 2: Misure**

Run: `make build && for p in 4096 204800; do go run ./tools/memtest -bin dist/gollmd -prompt $p; done && go run ./tools/loadtest -label fase2 -clients 10 -poll-stats 1s && go run ./tools/loadtest -label fase2-accesslog -clients 10 -gateway-args --access-log`
Expected:
- `complete: 50/50`;
- picchi entro +2 MiB dalla baseline;
- `rps` entro il 5% della riga di fase 1 con gli stessi parametri.

Aggiungi le righe a `docs/misure/baseline.md`.

- [ ] **Step 3: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add README.md docs/misure
git commit -m "📝 Document request tracking and record phase 2 measurements"
```

- [ ] **Step 4: Revisione Codex e merge**

Run: `codex exec review --base main`. Correggi i rilievi fondati e riporta all'utente quelli corretti e quelli respinti.

```bash
git switch main
git merge --no-ff fase-2-tracciamento -m "🔀 Merge phase 2: request tracking"
```
