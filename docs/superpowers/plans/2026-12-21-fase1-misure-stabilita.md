# Fase 1 · Misure e stabilità: piano di implementazione

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Misure ripetibili (memtest severo, loadtest, benchmark, baseline), nessuna attesa indefinita verso i provider ed errori nello stream riconosciuti.

**Architecture:**
- I timeout dopo gli header riusano il meccanismo attuale: `time.AfterFunc` annulla il contesto della richiesta upstream con una causa per fase.
- I commenti SSE prima del primo evento `data:` si trattengono nel buffer del primo blocco.
- Gli errori nello stream si cercano nella coda già conservata per usage.
- Gli strumenti di misura vivono in `tools/`.

**Tech Stack:** Go 1.27.5, libreria standard, `go.yaml.in/yaml/v4` (già presente).

**Spec:** `docs/superpowers/specs/2026-12-21-fase1-misure-stabilita-design.md`

## Global Constraints

- Nessuna nuova dipendenza nel modulo.
- `timeouts.first_data` ha default `30s` (scelta dell'utente) e deve essere positivo. È un cambio di comportamento: il commit che lo introduce usa 💥, così il changelog lo elenca fra le Breaking Changes (sotto 1.0.0 vale come una minor), e il README lo segnala. `timeouts.idle` ha default `0s` (spento) e non può essere negativo.
- Limite dei commenti SSE trattenuti: 64 KiB (`maxHeldBytes = 64 << 10`).
- Limite di tempo per i corpi di errore: 2 s (`errorBodyTimeout`, variabile di pacchetto sostituibile nei test).
- Cause pubbliche, esatte: `timeout waiting for response headers`, `timeout waiting for the first data`, `idle timeout`, `no data before limit`, `no data before end`, `upstream stream error`.
- **Fine del corpo senza dati:** una risposta 2xx che termina senza un evento `data:` (se SSE) o senza alcun byte (altrimenti) è un fallimento riprovabile con causa `no data before end`, come chiede P4 ("corpo vuoto consente il fallback").
- Il corpo inoltrato al client non cambia mai.
- Codice e commenti in inglese; README, `docs/` e dashboard in italiano.
- Ramo `fase-1-misure`, commit gitmoji senza `Co-authored-by`, merge `--no-ff`, revisione `codex exec review --base main` prima del merge.

## Review Focus

- **Un provider invia solo righe vuote o `\r\n` dopo gli header:** in SSE non sono dati, quindi vale `first_data`. Coperto da `TestFirstDataIgnoresBlankLines` (task 2).
- **Un evento `data:` spezzato fra due letture** (`da` + `ta: {...}`): non deve scambiare il primo pezzo per un dato né perdere il secondo. Coperto da `TestHasDataAcrossReads` (task 2).
- **Un client lento che legge piano con `idle` attivo:** lo stream non deve essere interrotto per colpa della scrittura. Coperto da `TestIdleIgnoresSlowClient` (task 3).
- **Una risposta JSON non in streaming che contiene la parola `error` nel testo:** non è un errore. Coperto da `TestStreamErrorIgnoresContent` (task 5).
- **Un reload che cambia `first_data` mentre una richiesta aspetta:** la richiesta in corso usa il valore con cui è partita. Il proxy riceve già lo snapshot `cfg`, quindi nessun test nuovo; verificalo in revisione.

---

### Task 1: La gara del timer degli header

**Files:**
- Modify: `internal/proxy/proxy.go` (`send`)
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces: `func headerFailure(stopped bool, err error, cause error) (reason string, timeout bool)`, usata solo da `send`.

- [ ] **Step 1: Crea il ramo**

Run: `git switch -c fase-1-misure`

- [ ] **Step 2: Scrivi il test che fallisce**

```go
func TestHeaderFailure(t *testing.T) {
	for _, c := range []struct {
		stopped     bool
		err, cause  error
		wantTimeout bool
	}{
		{false, nil, nil, true},                         // timer fired, response arrived, cancel not run yet
		{false, nil, errHeaderTimeout, true},
		{false, errors.New("x"), errHeaderTimeout, true},
		{true, errors.New("refused"), nil, false},
	} {
		reason, timeout := headerFailure(c.stopped, c.err, c.cause)
		if timeout != c.wantTimeout || reason == "" {
			t.Errorf("%+v -> %q %v", c, reason, timeout)
		}
	}
}
```

- [ ] **Step 3: Verifica che fallisca**

Run: `go test ./internal/proxy -run TestHeaderFailure`
Expected: FAIL, `undefined: headerFailure`.

- [ ] **Step 4: Implementa**

- `headerFailure` restituisce timeout se `!stopped` o se `cause` è `errHeaderTimeout`; altrimenti `"network error: " + err.Error()`.
- In `send`, quando `!timer.Stop() || err != nil`, chiama `headerFailure(stopped, err, context.Cause(ctx))`. Calcola `stopped` una sola volta.

- [ ] **Step 5: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "🐛 Treat a header timer that fired as a timeout even when the response arrived"
```

### Task 2: Timeout del primo dato e commenti SSE

**Files:**
- Modify: `internal/config/config.go` (`Timeouts`, default, `validate`)
- Modify: `internal/proxy/proxy.go` (`send`, nuova `hasData`)
- Test: `internal/config/config_test.go`, `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces:
  - `config.Timeouts.FirstData time.Duration` con tag `yaml:"first_data"`;
  - `config.Timeouts.Idle time.Duration` con tag `yaml:"idle"` (usato nel task 3);
  - `var errFirstDataTimeout = errors.New("timeout waiting for the first data")`;
  - `func hasData(b []byte) bool`.

- [ ] **Step 1: Test di configurazione**

Estendi i test esistenti:
- in `TestParseAppliesDefaults`: `c.Timeouts.FirstData == 30*time.Second && c.Timeouts.Idle == 0`;
- in `TestParseRejectsInvalidConfig`: `"timeouts: {first_data: 0s}"` e `"timeouts: {idle: -1s}"`;
- in `TestParseOverridesDefaults`: `first_data: 5s` e `idle: 1m`.

- [ ] **Step 2: Test del proxy**

```go
func TestHasData(t *testing.T) {
	for in, want := range map[string]bool{
		"": false, ": ping\n\n": false, "\n\r\n": false, "data: {}\n": true,
		": ping\n\ndata: x\n": true, "da": false, "event: x\ndata: y\n": true,
	} {
		if hasData([]byte(in)) != want {
			t.Errorf("%q", in)
		}
	}
}
```

Test di comportamento con `start(t, "timeouts: {first_data: 50ms}\n", true, first, second)` e `second := fake(t, status(200, okBody))`:

| Test | `first` invia | Atteso |
|---|---|---|
| `TestFirstDataTimeoutFailsOver` | header SSE e flush, poi attende `r.Context().Done()` | 200 con `okBody`; tentativo di `first` con `Error == "timeout waiting for the first data"` |
| `TestFirstDataIgnoresCommentsAndBlankLines` | `": ping\n\n"` e `"\r\n"` ogni 10 ms, mai `data:` | come sopra |
| `TestHeldCommentsAreForwarded` | `": a\n\n"`, poi `"data: x\n\ndata: [DONE]\n\n"` | corpo esattamente `": a\n\ndata: x\n\ndata: [DONE]\n\n"`; `second.calls == 0` |
| `TestHeldCommentsLimit` | 70 KiB di righe `": ...\n"` senza dati | failover su `second`; causa `no data before limit` |
| `TestHasDataAcrossReads` | `"da"`, flush, 10 ms, `"ta: x\n\n"` | corpo `"data: x\n\n"` |
| `TestEmptyBodyFailsOver` | header 200 `application/json`, corpo vuoto | failover su `second`; causa `no data before end` |
| `TestOnlyCommentsThenEOFFailsOver` | header SSE, `": a\n\n"`, fine | failover su `second`; causa `no data before end` |

Regola di precedenza, da coprire con due test in più:

- `TestFirstDataFollowsResponseType`: richiesta in streaming, risposta 200 `application/json` con `okBody`. Il primo byte basta, nessuna attesa di `data:`, nessun failover. È la regola che tiene valido `TestFailoverBeforeFirstByte`.
- `TestNonRetriableStatusIsForwarded`: risposta 400 `text/event-stream` con corpo `{"error":{}}` senza righe `data:`. Il client riceve 400 e quel corpo, e `second.calls == 0`.

Per una risposta non SSE, `first_data` scade solo se non arriva nessun byte dopo gli header.

- [ ] **Step 3: Verifica che falliscano**

Run: `go test ./internal/config ./internal/proxy`
Expected: FAIL, campi e funzioni mancanti.

- [ ] **Step 4: Implementa la config**

- Default `FirstData: 30 * time.Second`.
- `validate`: `FirstData <= 0` → `"every timeout must be positive"`; `Idle < 0` → `"timeouts.idle cannot be negative"`.

- [ ] **Step 5: Implementa `send`**

- Dopo `timer.Stop()` riuscito arma `time.AfterFunc(firstData, func() { cancel(errFirstDataTimeout) })`.
- Leggi in un buffer che cresce fino a `maxHeldBytes + bufferSize`, finché:
  - se lo stato è 2xx e il `Content-Type` della risposta inizia con `text/event-stream`, `hasData(buf[:n])` è vero;
  - in ogni altro caso, `n > 0`;
  - oppure EOF, errore o limite raggiunto.
- Ferma il timer. Se scaduto, causa `errFirstDataTimeout` con `timeout = true`.
- Limite superato senza dati → `fail.reason = "no data before limit"`.
- EOF senza dati con stato 2xx → `fail.reason = "no data before end"`, riprovabile e senza cooldown. Con stato non riprovabile (per esempio 400) e corpo vuoto, la risposta si inoltra come oggi (`result.eof`).
- `hasData` è vero se una riga che inizia con `data:` è completa (seguita da `\n`) o, alla fine del buffer, se il frammento inizia con `data:`.

- [ ] **Step 6: Verifica e commit**

Run: `go test -race ./internal/config ./internal/proxy`
Expected: PASS.

```bash
git add internal/config internal/proxy
git commit -m "💥 Add the first_data timeout, on by default at 30s, and hold SSE comments until the first event"
```

### Task 3: Timeout di inattività

**Files:**
- Modify: `internal/proxy/proxy.go` (`relay`, tipo `response`)
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Consumes: `config.Timeouts.Idle` (task 2).
- Produces: `var errIdleTimeout = errors.New("idle timeout")`.

- [ ] **Step 1: Scrivi i test**

| Test | Config | Upstream | Atteso |
|---|---|---|---|
| `TestIdleTimeoutCutsSilentStream` | `idle: 50ms` | `data: a\n\n`, poi `select` su `r.Context().Done()` e `time.After(2s)`; il client usa `http.Client{Timeout: 3 * time.Second}`, così il test fallisce in tempo anche senza implementazione | il client vede la connessione troncata (`io.ReadAll` con errore); tentativo con `Error == "idle timeout"`; `g.rt.Remaining(target) > 0` |
| `TestIdleKeepsRegularStream` | `idle: 50ms` | 15 blocchi ogni 20 ms | corpo completo, nessun errore |
| `TestIdleIgnoresSlowClient` | `idle: 50ms` | 200 blocchi da 8 KiB senza pause | il client legge un blocco ogni 5 ms con `bufio.Reader` piccolo; corpo completo |

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/proxy -run Idle`
Expected: FAIL.

- [ ] **Step 3: Implementa**

- In `relay`, con `Idle > 0`, un timer creato una volta. Prima di ogni `res.Body.Read` chiama `Reset(idle)`, dopo `Stop()`; durante `w.Write` e `Flush` il timer è fermo.
- Allo scadere, `res.cancel(errIdleTimeout)`.
- Quando `upstreamErr != nil` e `context.Cause` è `errIdleTimeout`, `attempt.Error = "idle timeout"`; il resto del percorso "stream interrotto" resta uguale (cooldown, panic `ErrAbortHandler`).
- `response` deve esporre il contesto per leggere la causa: aggiungi il campo `ctx context.Context`.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "✨ Add the idle timeout for upstream streams"
```

### Task 4: Corpi di errore e disconnessione del client

**Files:**
- Modify: `internal/proxy/proxy.go` (`send`)
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces: `var errorBodyTimeout = 2 * time.Second`.

- [ ] **Step 1: Scrivi i test**

- `TestStuckErrorBodyFailsOver`: `errorBodyTimeout = 50 * time.Millisecond` (ripristinato con `t.Cleanup`). `first` invia header 429, un byte e flush, poi attende `r.Context().Done()`. Con failover verso `second` il client riceve 200 entro 1 s.
- `TestClientLeavesDuringStream`: l'upstream invia un blocco ogni 10 ms per 2 s. Il client legge il primo blocco e annulla. Dopo `g.Close()`, `g.rt.Remaining(target) == 0`.
- `TestTimersDoNotLeak`: `runtime.NumGoroutine()` prima. 1000 richieste con `first_data: 5ms` verso un upstream che invia gli header e poi aspetta al massimo 1 s. Dopo `g.Close()`, `http.DefaultClient.CloseIdleConnections()` e un'attesa fino a 2 s in cui si ricontrolla ogni 50 ms, le goroutine stanno entro ±2 da quelle iniziali.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/proxy -run 'Stuck|ClientLeaves|Leak'`
Expected: errore di compilazione, `undefined: errorBodyTimeout`. Dopo aver dichiarato la sola variabile, `TestStuckErrorBodyFailsOver` fallisce per timeout; gli altri possono passare già, e restano come regressione. L'upstream del test aspetta al massimo 3 s (`select` con `time.After`), per non bloccare la suite.

- [ ] **Step 3: Implementa**

Prima di `io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))`, arma `time.AfterFunc(errorBodyTimeout, func() { cancel(nil) })` e fermalo dopo.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "🐛 Bound the time spent draining upstream error bodies"
```

### Task 5: Errori dentro lo stream (F6)

**Files:**
- Modify: `internal/proxy/usage.go` (nuovo metodo)
- Modify: `internal/proxy/proxy.go` (`relay`)
- Test: `internal/proxy/proxy_test.go`

**Interfaces:**
- Produces: `func (t *tailBuffer) streamError(sse, complete bool) bool` e i campi `tailBuffer.trimmed` e `tailBuffer.atLineStart`.

- [ ] **Step 1: Scrivi i test**

```go
func TestStreamError(t *testing.T) {
	for in, want := range map[string]bool{
		`data: {"error":{"message":"overloaded","code":502}}` + "\n\n":                   true,
		`data: {"choices":[{"finish_reason":"error"}],"error":{"code":1}}` + "\n\n":      true,
		`data: {"choices":[{"finish_reason":"error"}]}` + "\n\n":                         false,
		`data: {"error":null}` + "\n\n":                                                  false,
		`data: {"metadata":{"error":{"code":1}}}` + "\n\n":                            false,
		`data: {"choices":[{"delta":{"content":"the \"error\": {x}"}}]}` + "\n\n":        false,
	} {
		var tb tailBuffer
		tb.add([]byte(in))
		if tb.streamError(true, true) != want {
			t.Errorf("%s", in)
		}
	}
}
```

- `TestStreamErrorIgnoresContent`: risposta JSON 200 con `"content":"error: none"` → nessun errore nel tentativo.
- `TestStreamErrorOutsideWindow`: un evento di errore seguito da 40 KiB di eventi normali non viene rilevato. È il limite documentato.
- `TestStreamErrorIsRecorded`: upstream SSE con `data: {"choices":[]}\n\n` + `data: {"error":{"message":"x"}}\n\n`. Il client riceve esattamente quel corpo, senza troncamento; il tentativo ha `Error == "upstream stream error"`; il target va in cooldown di errore.

- [ ] **Step 2: Verifica che falliscano**

Run: `go test ./internal/proxy -run StreamError`
Expected: FAIL, `streamError` non definito.

- [ ] **Step 3: Implementa**

- `streamError(sse bool, complete bool)` esamina solo il livello superiore di ogni oggetto:
  - con `sse`, divide la coda in righe e decodifica ogni riga `data: {...}` completa come `map[string]json.RawMessage`, scartando la prima riga solo se la coda inizia a metà di una riga (`trimmed && !atLineStart`);
  - senza `sse`, decodifica l'intero corpo solo se `complete`, cioè se la coda non è mai stata tagliata.
- È vero se una chiave `error` di primo livello ha come valore un oggetto, non `null` né una stringa.
- `tailBuffer` ottiene i campi `trimmed bool` e `atLineStart bool`. `add`, quando taglia, imposta `trimmed` e registra in `atLineStart` se il byte appena prima del nuovo inizio è `\n`. Un evento di errore completo che inizia esattamente al confine resta quindi rilevato: aggiungi il caso `TestStreamErrorAtBoundary`.
- In `relay`, a stream completato con `res.StatusCode < 300`, se `tail.streamError(sse, !tail.trimmed)` è vero, dove `sse` indica un `Content-Type` della risposta che inizia con `text/event-stream`, imposta `attempt.Error = "upstream stream error"` e chiama `p.cooldown(cfg, target, &failure{})`. Nessun panic: la risposta è arrivata intera.

- [ ] **Step 4: Verifica e commit**

Run: `go test -race ./internal/proxy`
Expected: PASS.

```bash
git add internal/proxy
git commit -m "✨ Record errors sent inside a 200 stream as failed attempts"
```

### Task 6: memtest severo e modalità JSON

**Files:**
- Modify: `tools/memtest/main.go`

- [ ] **Step 1: Implementa**

- Flag `-mode sse|json` (default `sse`) e `-stderr` (inoltra lo stderr di `gollmd` a quello di `memtest`, per `GODEBUG=gctrace=1`; l'ambiente passa già al processo figlio). In `json` l'upstream risponde un oggetto completo con `usage` dopo `chunks × 20 ms` e la richiesta ha `"stream":false`.
- Una risposta è completa se lo stato è 200 e:
  - in `sse` il corpo contiene esattamente `chunks` righe `data: {` seguite da `data: [DONE]`;
  - in `json` il corpo si decodifica e contiene `choices`.
- Il simulatore conta le richieste attive e conserva il massimo; `memtest` lo stampa come `upstream max concurrency: N`.
- Conta le risposte complete con `atomic.Int32`. A fine prova stampa `complete: N/M` e, se `N != M`, termina con `os.Exit(1)` dopo aver chiuso `gollmd`.

- [ ] **Step 2: Verifica**

Run: `make build && go run ./tools/memtest -bin dist/gollmd -streams 10 -chunks 20; echo $?`
Expected: `complete: 10/10`, uscita 0.

Run: `go run ./tools/memtest -bin dist/gollmd -streams 10 -chunks 20 -mode json; echo $?`
Expected: `complete: 10/10`, uscita 0.

Verifica il fallimento con una config temporanea che punta a un upstream inesistente, modificando la costruzione dello YAML solo in locale: `complete: 0/10`, uscita 1. Non committare la modifica.

- [ ] **Step 3: Commit**

```bash
git add tools/memtest
git commit -m "🧪 Make memtest fail on incomplete responses and measure JSON too"
```

Se l'hook gitmoji non accetta 🧪, usa `✅`.

### Task 7: loadtest

**Files:**
- Create: `tools/loadtest/main.go`
- Create: `tools/loadtest/main_test.go`

**Interfaces:**
- Produces: il comando `go run ./tools/loadtest`, che stampa una riga JSON con le chiavi `label`, `goos`, `goarch`, `go`, `gogc`, `gomemlimit`, `mode`, `scenario`, `clients`, `started`, `completed`, `rps`, `direct`, `gateway`, `added_first_byte_p95_ms` e `added_total_p95_ms`. `direct` e `gateway` hanno ciascuno `header_ms`, `first_byte_ms` e `total_ms`, con `p50`, `p95` e `p99`.
- Produces: `func percentile(sorted []time.Duration, p float64) time.Duration` (nearest rank, come `metrics.stats`).

- [ ] **Step 1: Test delle funzioni pure**

```go
func TestPercentile(t *testing.T) {
	s := []time.Duration{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if percentile(s, 0.95) != 10 || percentile(s, 0.5) != 5 {
		t.Fail()
	}
}
```

- [ ] **Step 2: Implementa il comando**

Flag e default:

| Flag | Default |
|---|---|
| `-bin` | `dist/gollmd` |
| `-mode` | `sse` |
| `-clients` | `10` |
| `-requests` | `1000` |
| `-prompt` | `4096` |
| `-chunks` | `20` |
| `-chunk-delay` | `5ms` |
| `-first-delay` | `0` |
| `-scenario` | `ok` (anche `fail429`, `timeout`, `interrupt`) |
| `-label` | vuoto (descrive il binario; sostituisce `git rev-parse`) |
| `-duration` | `0` (se > 0 ignora `-requests` e alterna 30 s di carico e 30 s di riposo) |
| `-poll-stats` | `0` (se > 0 legge `/stats` e `/metrics` a quell'intervallo) |

Comportamento:
- Simulatore: `ok` risponde normalmente; `fail429` prevede due provider, il primo sempre 429 e il secondo ok, con alias `failover: true`; `timeout` prevede un primo provider che non invia gli header e un secondo ok (dettagli sotto).
- I client alternano una richiesta diretta al simulatore e una tramite gateway, con lo stesso corpo e una connessione calda per percorso. Nei scenari `fail429` e `timeout` la richiesta diretta va al provider che risponde bene.
- I primi `-warmup` richieste per client (default 20) non entrano nelle misure.
- **Tempi:**
  - header: `httptrace.ClientTrace.GotFirstResponseByte`;
  - primo byte del corpo: istante della prima `Read` del corpo che restituisce più di 0 byte;
  - totale: fine del corpo.
- Le differenze a coppie si calcolano sul primo byte del corpo (`added_first_byte_p95_ms`, la misura del budget di 5 ms) e sul totale (`added_total_p95_ms`).
- Per i scenari di failover la config generata ha `cooldown: {rate_limit: 0s, error: 0s}`, così ogni richiesta attraversa davvero il failover. Il simulatore risponde 429 senza `Retry-After`.
- Lo scenario `timeout` usa `timeouts: {header: 200ms, stream_header: 200ms}` e un primo provider che non invia gli header. Non usa `first_data`, così la stessa prova gira anche sul binario della revisione di partenza.
- Flag `-gateway-args` (argomenti extra per `gollmd`, per esempio `--access-log`) e `-extra-yaml` (testo aggiunto alla config generata). Servono alle fasi 2 e 5.
- Lo scenario `interrupt` fa interrompere al simulatore uno stream su dieci dopo metà dei blocchi; per questo scenario le interruzioni sono attese e contate a parte.
- Con `-duration`, `rss_cycles_mb` elenca per ogni ciclo la coppia `[inizio riposo, fine riposo]` della RSS di `gollmd`: una fine riposo che cresce di ciclo in ciclo indica una perdita. Heap vivo, goroutine e connessioni del gateway non si leggono da fuori senza un endpoint di debug, che questa fase non aggiunge: la baseline registra la lacuna.
- Il risultato aggiunge `label`, `upstream_max_concurrency`, `cpu_user_ms` e `cpu_sys_ms` (da `cmd.ProcessState` dopo `SIGTERM`), e `rss_start_mb` e `rss_end_mb` (campionate con `ps` come in `memtest`).
- Termina con codice 1 se `completed != started`, escluse le interruzioni attese dello scenario `interrupt`.

- [ ] **Step 3: Verifica**

Run: `make build && go run ./tools/loadtest -requests 200; echo $?`
Expected: una riga JSON con `completed` uguale a `started` e uscita 0.

Run: `go run ./tools/loadtest -requests 50 -scenario fail429`
Expected: riga JSON valida.

- [ ] **Step 4: Commit**

```bash
git add tools/loadtest
git commit -m "✨ Add a load test that compares direct and gateway latency"
```

### Task 8: Benchmark

**Files:**
- Create: `internal/proxy/bench_test.go`
- Create: `internal/metrics/bench_test.go`

- [ ] **Step 1: Scrivi i benchmark**

- `BenchmarkParseRequest/4KiB` e `/200KiB`: `parseRequest` su `httptest.NewRequest` con `httptest.NewRecorder`.
- `BenchmarkBuildBody/4KiB` e `/200KiB`: con `includeUsage` vero e `stream` vero.
- `BenchmarkTailUsage`: `tailBuffer` riempito con 200 blocchi SSE e `usage` finale.
- `BenchmarkRecordParallel`: `b.RunParallel` con `Registry.Record` su 10 target.

Tutti con `b.ReportAllocs()`.

- [ ] **Step 2: Verifica**

Run: `go test -run '^$' -bench . -benchmem -count 1 ./internal/proxy ./internal/metrics`
Expected: tutti i benchmark stampano `B/op` e `allocs/op`.

- [ ] **Step 3: Commit**

```bash
git add internal/proxy/bench_test.go internal/metrics/bench_test.go
git commit -m "✅ Add benchmarks for parsing, body rewrite, usage and metrics"
```

### Task 9: Baseline e documentazione

**Files:**
- Create: `docs/misure/baseline.md`
- Modify: `README.md`, `examples/gollmd.yaml`, `docs/obiettivi.md` (sezione 7, comandi)

- [ ] **Step 1: Misura la baseline**

Sul commit di partenza della fase (`git merge-base HEAD main`), in una worktree temporanea, compila `gollmd` e usa gli strumenti di questo ramo. Per i benchmark copia nella worktree `internal/proxy/bench_test.go` e `internal/metrics/bench_test.go`, che usano solo funzioni già presenti alla revisione di partenza. Usa `-label` con il commit misurato. Ogni scenario di `loadtest` gira 5 volte; si riportano mediana e intervallo.
- `memtest` con prompt da 4096 e 204800 byte, 5 esecuzioni ciascuno, e con 204800 byte anche a 1 e 10 stream;
- `loadtest` `ok` in `sse` e `json` con 1, 10 e 50 client;
- `loadtest` `fail429`, `timeout`, `interrupt`, e `ok` con `-poll-stats 1s`;
- `loadtest -duration 30m` una volta, solo su `HEAD`;
- le pause del GC con `GODEBUG=gctrace=1 go run ./tools/memtest -stderr …` da 204800 byte, annotate a mano;
- la prova di pressione sulla memoria (1 MiB con limite configurato) si rimanda alla fase 3, che introduce il limite; la baseline lo annota.
- i benchmark con `-count 5`.

Poi ripeti tutto su `HEAD`.

- [ ] **Step 2: Scrivi `docs/misure/baseline.md`**

- Tabella della sezione 7 degli obiettivi, con una riga per scenario e commit: mediana e intervallo dei picchi RSS, B/op, p95 del primo byte, p95 totale, richieste/s, `added_p95_ms`.
- In testa: macchina, sistema operativo, versione Go, parametri del runtime.
- Una riga vuota "Raspberry Pi 3" da compilare a mano.

- [ ] **Step 3: Aggiorna la documentazione**

- **README:**
  - nella tabella dei campi, `timeouts.first_data` e `timeouts.idle` con default e significato, e un avviso: `first_data` attivo a 30s cambia il comportamento per i provider che tardano il primo token;
  - riscrivi la decisione "Timeout solo sugli header" in "Timeout per fase", spiegando perché `idle` è spento di default;
  - una riga sugli errori nello stream sotto "Failover solo prima del primo byte", con il limite: un errore seguito da più di 16 KiB di dati esce dalla coda conservata e non viene rilevato;
  - nella sezione di memtest, `-mode` e il codice d'uscita;
  - una riga su `tools/loadtest`.
- **`examples/gollmd.yaml`:** `first_data: 60s`, come `stream_header`, e `idle` commentato.
- **Obiettivi, sezione 7:** sostituisci "Oggi occorre controllare anche i messaggi di errore di memtest" con il comando `loadtest`.

- [ ] **Step 4: Verifica e commit**

Run: `make check`
Expected: PASS.

```bash
git add docs/misure README.md examples/gollmd.yaml docs/obiettivi.md
git commit -m "📝 Record the phase 1 baseline and document the new timeouts"
```

### Task 10: Revisione e merge

- [ ] **Step 1: Confronto finale**

Run: `make build && for p in 4096 204800; do go run ./tools/memtest -bin dist/gollmd -prompt $p; done`
Expected: `complete: 50/50` in entrambi i casi e picchi entro ±5% della baseline.

- [ ] **Step 2: Revisione Codex**

Run: `codex exec review --base main`
Correggi i rilievi fondati e ripeti la revisione se cambia il comportamento. Riporta all'utente i rilievi corretti e quelli respinti con il motivo.

- [ ] **Step 3: Merge**

```bash
git switch main
git merge --no-ff fase-1-misure -m "🔀 Merge phase 1: measurements and timeouts"
```

Il push lo decide l'utente.
