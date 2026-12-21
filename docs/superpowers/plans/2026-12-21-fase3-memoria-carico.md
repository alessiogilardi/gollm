# Fase 3 · Memoria e carico: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:**
- Meno copie del corpo delle richieste.
- Un tetto opzionale alle richieste ammesse.
- Un limite al tempo di invio del corpo e alla lunghezza dei nomi modello.
- Timeout configurabili per provider.

**Architecture:**
- La memoria si riduce dentro `proxy`: lettura dimensionata, corpo riusato fra tentativi, riferimenti rilasciati prima dell'inoltro.
- L'ammissione è un contatore atomico nel `Server`, confrontato con il limite della config corrente.
- I timeout per provider si risolvono in validazione e si leggono con `Config.TimeoutsFor`.

**Tech Stack:** Go 1.27.5, libreria standard.

**Spec:** `docs/superpowers/specs/2026-12-21-fase3-memoria-carico-design.md` (prerequisito: fasi 1 e 2 completate).

## Global Constraints

| Campo | Default | Note |
|---|---|---|
| `server.max_concurrent` | `0` | nessun limite |
| `server.body_timeout` | `30s` | positivo |
| `providers.*.timeouts` | assente | stessi campi di `timeouts`, ereditati se assenti |

- Al limite di concorrenza: 503, `type` `server_error`, `code` `gateway_busy`, `Retry-After: 1`. Corpo oltre `body_timeout`: 408 `body_timeout`. Nome modello non configurato oltre 256 byte: 400 `model_too_long`.
- `gollm_admitted_requests` è distinto da `gollm_inflight_requests`.
- Il contenuto semantico del corpo inoltrato non cambia. Throughput entro il 5% della misura di inizio fase.
- Ramo `fase-3-memoria`, commit gitmoji, merge `--no-ff`, revisione `codex exec review --base main`.

## Review Focus

- **Un failover fra un provider con `include_usage` e uno senza:** i due tentativi devono inviare corpi diversi, perché il corpo riusato vale solo a parità di decisione. Coperto da `TestBodyReuseRespectsIncludeUsage` (task 1).
- **`Content-Length` assente o falso** (chunked, oppure maggiore del corpo reale): la lettura resta corretta e limitata da `max_body_bytes`. Coperto da `TestParseWithoutContentLength` (task 1).
- **Un reload che abbassa `max_concurrent` sotto le richieste attive:** nessuna richiesta in corso viene interrotta; le nuove sono rifiutate finché non si scende sotto il limite. Coperto da `TestLimitLoweredByReload` (task 2).
- **Un client che invia il corpo lentamente e un altro veloce, con limite 1:** il lento riceve 408 allo scadere e libera il posto. Coperto da `TestSlowBodyReleasesSlot` (task 3).
- **Un provider con override di `idle` a 0 e il globale a 1m:** lo zero esplicito spegne l'idle per quel provider. Coperto da `TestProviderTimeoutExplicitZero` (task 4).

---

### Task 1: Meno copie del corpo

**Files:**
- Modify: `internal/proxy/proxy.go` (`parseRequest`, `send`, `buildBody`, `Chat`)
- Test: `internal/proxy/proxy_test.go`, `internal/proxy/bench_test.go`

**Interfaces:**
- Produces: `type bodyCache struct{ model string; usage bool; body []byte }`, locale a `Chat`, passato a `send` per puntatore.
- Consumes: in `Chat`, `req` è la richiesta decodificata (`request`) e `rec` la richiesta logica di fase 2.

- [ ] **Step 1: Misura di partenza**

Crea il ramo con `git switch -c fase-3-memoria`. Aggiungi a `internal/proxy/bench_test.go` `BenchmarkChat/200KiB-1attempt` e `/200KiB-2attempts`: `Chat` completo su un `httptest.Server` locale che risponde JSON, nel secondo caso con il primo target che risponde 503, misurato con `b.ReportAllocs()`. È la misura "per richiesta" della spec e l'unica che vede il riuso del corpo. Committa il benchmark da solo (`✅ Add a whole-request benchmark`), poi esegui:
- `go test -run '^$' -bench 'Chat|ParseRequest|BuildBody' -benchmem -count 5 ./internal/proxy > /tmp/before.txt`;
- `loadtest -label fase3-start` con 10 e 50 client, in `sse` e `json`, 5 volte ciascuno;
- `memtest` con prompt da 4096 e 204800 byte, 5 esecuzioni ciascuno, senza `GOMEMLIMIT`.

Annota i risultati: sono il riferimento di questa fase. Se servono le misure fino a 1 MiB, alza `max_body_bytes` solo nella config generata (`-extra-yaml`).

- [ ] **Step 2: Scrivi i test**

- `TestBodyReuseRespectsIncludeUsage`: alias con failover su `p0` (`include_usage: true`), che risponde 503, e `p1` (senza). `p0` riceve `stream_options`, `p1` no.
- `TestBodyReuseSameModel`: due target dello stesso provider con lo stesso modello reale; il secondo riceve un corpo identico byte per byte al primo.
- `TestParseWithoutContentLength`: richiesta con `ContentLength = -1` e corpo di 300 KiB, poi con `Content-Length` dichiarato 10 e corpo reale di 20 byte. Il primo caso è accettato; il secondo è rifiutato da `net/http` o letto entro il limite, senza panic.
- `TestUnicodeAndEscapesPreserved`: i messaggi con `"\u00e8"`, `"\\\""`, emoji e JSON annidato nei tool arrivano al provider con lo stesso valore dopo la decodifica.

- [ ] **Step 3: Verifica che i test passino già**

Run: `go test ./internal/proxy`
Expected: PASS. Questi test proteggono la semantica durante la modifica.

- [ ] **Step 4: Implementa**

- `parseRequest` legge con un `bytes.Buffer` che, se `0 < r.ContentLength <= limit`, cresce a `ContentLength + bytes.MinRead` prima di `ReadFrom`.
- `send` riceve `*bodyCache` e chiama `buildBody` solo se modello o decisione su `include_usage` cambiano.
- Prima di `relay`, `Chat` imposta `req.fields = nil` e `res.Request = nil`.

- [ ] **Step 5: Confronto**

Run: `go test -run '^$' -bench 'Chat|ParseRequest|BuildBody' -benchmem -count 5 ./internal/proxy`
Expected: `B/op` di `BenchmarkChat/200KiB-2attempts` ridotto di almeno il 20% rispetto allo step 1. `BuildBody` da solo non cambia, perché il riuso avviene in `send`.

Ripeti `memtest` e annota il nuovo picco. Se `B/op` non scende del 20%, profila con `-memprofile` e valuta la riscrittura mirata del campo `model` (approccio 2 della spec) solo se il profilo la indica come costo dominante.

- [ ] **Step 6: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "⚡️ Size the request buffer, reuse the encoded body and drop it before relaying"
```

### Task 2: Limite di ammissione

**Files:**
- Modify: `internal/config/config.go` (`Server.MaxConcurrent`), `internal/server/server.go` (`track`, campo `admitted`), `internal/metrics/metrics.go` (gauge)
- Test: `internal/config/config_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Consumes: `track` (fase 2).
- Produces:
  - `config.Server.MaxConcurrent int` con tag `yaml:"max_concurrent"`;
  - `func (s *Server) admit(cfg *config.Config) (release func(), ok bool)`;
  - `func (r *Registry) SetAdmitted(n int64)`, che pubblica `gollm_admitted_requests`.

- [ ] **Step 1: Scrivi i test**

- Config: default 0; `max_concurrent: -1` è un errore.
- `TestBusyIsImmediate`: con `max_concurrent: 2`, due stream bloccati nell'upstream e una terza richiesta. La terza riceve 503 `gateway_busy` con `Retry-After: 1` in meno di 100 ms, l'upstream ha ricevuto 2 chiamate e `/healthz` e `/stats` rispondono.
- `TestCancelFreesSlot`: annullando uno dei due stream, una nuova richiesta passa.
- `TestErrorsFreeSlot`: con limite 1, una richiesta con JSON non valido, una con timeout degli header e una interrotta; dopo ciascuna, la successiva viene ammessa.
- `TestUnauthorizedDoesNotTakeSlot`: con limite 1 e uno stream bloccato, una richiesta con chiave errata riceve 401, non 503.
- `TestLimitLoweredByReload`: con limite 3 e 3 stream attivi, un reload porta il limite a 1. I 3 stream finiscono regolarmente; una nuova richiesta riceve 503 finché ne restano attivi più di 0, poi passa.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- `admit` incrementa un `atomic.Int64`; se il limite è > 0 e il valore supera il limite, decrementa e restituisce `ok = false`.
- La chiamata avviene dopo `auth` e prima del proxy: la catena diventa `track(auth(admitted(proxy.Chat)))`, dove `admitted` è un wrapper che chiama `admit` e, se rifiuta, scrive l'errore e imposta sulla richiesta logica `Outcome = rejected`, `Status = 503` e `Reason = "gateway_busy"` (campo `Request.Reason` della fase 2).
- `release` è chiamato in `defer`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/config ./internal/server`
Expected: PASS.

```bash
git add internal/config internal/server internal/metrics
git commit -m "✨ Add server.max_concurrent with an immediate 503 gateway_busy"
```

### Task 3: Tempo del corpo e nomi modello

**Files:**
- Modify: `internal/config/config.go` (`Server.BodyTimeout`), `internal/proxy/proxy.go` (`parseRequest`, `Chat`)
- Test: `internal/config/config_test.go`, `internal/proxy/proxy_test.go`, `internal/server/server_test.go`

**Interfaces:**
- Produces:
  - `config.Server.BodyTimeout time.Duration` con tag `yaml:"body_timeout"`;
  - `const maxModelName = 256`.

- [ ] **Step 1: Scrivi i test**

- Config: default 30s; 0 o un valore negativo sono errori.
- `TestSlowBodyReleasesSlot` (server): con `body_timeout: 100ms` e `max_concurrent: 1`, un client invia metà corpo e si ferma. Riceve 408 `body_timeout` entro 1 s, e una richiesta successiva viene ammessa.
- `TestModelTooLong` (proxy): un modello non configurato di 257 byte riceve 400 `model_too_long`; il registro dei target resta vuoto e la richiesta logica è `rejected`.
- `TestLongConfiguredAliasStillWorks` (proxy): un alias configurato di 300 caratteri funziona.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/proxy ./internal/server`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- **Tempo del corpo:**
  - nuova firma `parseRequest(w http.ResponseWriter, r *http.Request, limit int64, timeout time.Duration) (request, bool)`; aggiorna il chiamante in `Chat` e `BenchmarkParseRequest` (che passa `30*time.Second`);
  - `parseRequest` imposta la deadline con `http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout))` e la azzera con un `time.Time{}` dopo la lettura;
  - se l'errore di lettura è un timeout (`errors.Is(err, os.ErrDeadlineExceeded)`), risponde 408;
  - se `SetReadDeadline` non è supportato (`http.ErrNotSupported`, come con `httptest.ResponseRecorder`), prosegue senza deadline.
- **Nomi modello:** il controllo di lunghezza avviene in `Chat`, dopo il parsing, solo se il modello non è una chiave di `cfg.Aliases`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./...`
Expected: PASS.

```bash
git add internal
git commit -m "✨ Bound the time to receive a request body and the length of model names"
```

### Task 4: Timeout per provider (F7)

**Files:**
- Modify: `internal/config/config.go` (`Provider.Timeouts`, `validate`, `TimeoutsFor`), `internal/proxy/proxy.go` (uso)
- Test: `internal/config/config_test.go`, `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces:

```go
type TimeoutOverrides struct {
	StreamHeader *time.Duration `yaml:"stream_header"`
	Header       *time.Duration `yaml:"header"`
	FirstData    *time.Duration `yaml:"first_data"`
	Idle         *time.Duration `yaml:"idle"`
}
// Provider gains: Timeouts *TimeoutOverrides `yaml:"timeouts"`; resolved Timeouts `yaml:"-"`
func (c *Config) TimeoutsFor(provider string) Timeouts
```

- [ ] **Step 1: Scrivi i test**

- Config:
  - un override parziale eredita gli altri campi dal globale;
  - un override con `header: 0s` è un errore, con lo stesso messaggio del globale;
  - `TestProviderTimeoutExplicitZero`: `idle: 0s` nel provider con globale `1m` dà `TimeoutsFor(p).Idle == 0`;
  - un campo sconosciuto in `providers.p.timeouts` è un errore.
- Proxy, `TestPerProviderHeaderTimeout`: due provider muti nello stesso alias con failover, con `timeouts: {header: 50ms}` e `{header: 150ms}`, globale `120s`. La risposta è 504 fra 180 e 600 ms, e i due tentativi hanno durate vicine a 50 e 150 ms (±40 ms).
- Proxy, `TestPerProviderTimeoutReload`: un `Config` con `header: 50ms` per il provider, poi un secondo `Config` con `header: 300ms`. Una richiesta partita col primo scade a circa 50 ms anche se il secondo è pronto; la successiva, col secondo, scade a circa 300 ms. Il proxy usa lo snapshot ricevuto, come per gli altri campi.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/config ./internal/proxy`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- `validate` risolve ogni provider in un `Timeouts` completo, salvato nel campo `resolved`, e applica le stesse regole del globale.
- `TimeoutsFor` restituisce il risolto, o il globale per un provider sconosciuto.
- Il proxy sostituisce ogni lettura di `cfg.Timeouts` con `cfg.TimeoutsFor(target.Provider)`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/config ./internal/proxy`
Expected: PASS.

```bash
git add internal/config internal/proxy
git commit -m "✨ Allow per-provider timeouts that inherit the global ones"
```

### Task 5: Misure, documentazione e merge

**Files:**
- Modify: `README.md`, `examples/gollmd.yaml`, `docs/misure/baseline.md`

- [ ] **Step 1: Misure finali**

- `memtest` con prompt da 4096 e 204800 byte, 5 esecuzioni ciascuno, senza `GOMEMLIMIT`, poi con `GOMEMLIMIT=48MiB` (il valore di `deploy/gollmd.service`).
- `loadtest -clients 10` e `-clients 50` in `sse` e `json`.
- `memtest -streams 50 -prompt 1048576`, con e senza `max_concurrent: 10`. Aggiungi in questo task a `memtest` il flag `-extra-yaml`, come in `loadtest`, per alzare `max_body_bytes` e impostare il limite nella config generata. Misura: richieste accettate e rifiutate, RSS e recupero dopo la prova. È la prova di pressione rimandata dalla fase 1.
- Confronta con le misure del task 1, step 1.

Expected:
- `B/op` ridotto di almeno il 20%;
- `rps` entro il 5%;
- picco da 200 KiB senza `GOMEMLIMIT` registrato. Se resta sopra 50 MiB, scrivi in `docs/misure/baseline.md` il risultato e il compromesso; non cambiare la soglia.

- [ ] **Step 2: README ed esempio**

- La tabella dei campi aggiunge `server.max_concurrent`, `server.body_timeout` e `providers.*.timeouts`.
- Gli errori `gateway_busy`, `body_timeout` e `model_too_long`.
- La sezione "Consumo di memoria" usa i nuovi numeri, e spiega `GOMEMLIMIT` e `GOGC` per il Pi, con il valore del servizio systemd come protezione.
- Un esempio di override in `examples/gollmd.yaml`.

- [ ] **Step 3: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add tools/memtest
git commit -m "🔧 Let memtest append YAML to its generated config"
git add README.md examples/gollmd.yaml docs/misure
git commit -m "📝 Document load limits and per-provider timeouts and record phase 3 measurements"
```

- [ ] **Step 4: Revisione Codex e merge**

Run: `codex exec review --base main`. Correggi i rilievi fondati e riporta all'utente quelli corretti e quelli respinti.

```bash
git switch main
git merge --no-ff fase-3-memoria -m "🔀 Merge phase 3: memory and load limits"
```

La misura sul Pi resta un passo manuale dell'utente, da riportare in `docs/misure/baseline.md`.
