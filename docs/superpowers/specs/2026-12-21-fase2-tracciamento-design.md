# Fase 2 · Tracciamento minimo (F1, F2, F10, prima vista di F4)

**Obiettivi di riferimento:** F1, F2, F10 e F4 (punti 1 e 3) in [obiettivi](../../obiettivi.md), che resta la fonte delle regole di conteggio e dei criteri di accettazione. **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

Oggi l'unità di misura è il tentativo: una chiamata con failover conta due richieste, una disconnessione del client non lascia traccia, e un token assente vale zero. Chi gestisce il gateway non può ricostruire che cosa è successo a una richiesta.

## Obiettivi

- Ogni richiesta logica a `POST /v1/chat/completions` ha un ID del gateway, un solo esito finale e i propri tentativi.
- Il caso guida (429 poi 200) si ricostruisce da `/stats`, dalla dashboard e da una sola riga di log.
- I consumi distinguono valori comunicati, parziali e assenti, e la copertura si vede separata fra JSON e SSE.

## Non obiettivi

- Nomi client legati alle chiavi (fase 4): il campo client resta vuoto.
- Persistenza (fase 5).
- Limite di concorrenza (fase 3): qui si conta soltanto `inflight`.

## Anti-obiettivi

- ID di richiesta nelle label Prometheus.
- Cambiare il significato di `gollm_requests_total` o dei campi esistenti di `/stats`.
- Prompt, risposte, header arbitrari o corpi d'errore dei provider in log e metriche.

## Approcci considerati

1. **Middleware nel server che crea la richiesta e la passa nel contesto; il proxy aggiunge i tentativi (scelto).** La richiesta logica inizia prima dell'autenticazione, come dicono gli obiettivi, e il proxy resta indipendente dall'HTTP del server.
2. **Tutto nel proxy.** Più semplice, ma le richieste rifiutate per chiave errata non passerebbero mai dal proxy.
3. **Nuovo pacchetto `internal/trace`.** Separazione netta, ma duplica i ring e il lock già presenti in `metrics`.

Scelto il primo, con il modello dati in `metrics`, dove vivono già ring e lock.

## Decisioni

**Modello** (pacchetto `metrics`):

- `Request`: ID, inizio, alias, client, stream, esito, motivo del rifiuto locale (il `code` dell'errore), stato HTTP, durata totale, tempo al primo byte, tentativi.
  - Il primo byte è il primo byte del corpo scritto al client, da qualunque fonte: inoltro o errore del gateway. È assente solo se non si è scritto nulla.
  - Il failover si conta quando parte il secondo tentativo, non a fine richiesta.
- `Attempt` guadagna:
  - `Seq`, progressivo da 1;
  - `UpstreamID`, da `X-Request-Id` del provider;
  - `PromptKnown` e `CompletionKnown`, booleani accanto ai campi esistenti `PromptTokens` e `CompletionTokens`, che restano interi e valgono 0 quando il dato è ignoto *[scelta di Claude: i campi esistenti di `/stats` non cambiano tipo]*;
  - `Usage`, derivato dai due booleani: `reported` (entrambi), `partial` (uno solo) o `missing` (nessuno);
  - `Class`, la classe stabile dell'errore.

**Esiti:**

| Esito | Quando |
|---|---|
| `success` | risposta completata |
| `rejected` | rifiuto locale, zero tentativi (chiave errata, corpo non valido, modello sconosciuto) |
| `upstream_error` | tutti i target falliti, oppure uno stato 4xx non riprovabile inoltrato dal provider |
| `timeout` | tutti i target falliti per timeout |
| `canceled` | il client se ne va prima della fine |
| `interrupted` | stream interrotto dopo l'invio dello stato, compresi l'errore nello stream di F6 e il timeout `idle` |

**Classi d'errore dei tentativi:** `rate_limited`, `http_4xx`, `http_5xx`, `redirect` (vedi fase 4), `timeout_header`, `timeout_first_data`, `timeout_idle`, `network`, `missing_key`, `stream_interrupted`, `stream_error`, `canceled`.

**Tentativi annullati dal client** *[scelta di Claude]*:

- Entrano nella richiesta logica con classe `canceled`, sia durante `send` sia durante l'inoltro.
- I contatori esistenti per target (`gollm_requests_total`, `gollm_errors_total`) restano come oggi: un annullamento durante `send` non viene registrato; uno durante l'inoltro viene registrato senza errore.
- Il registro dei tentativi recenti di `/stats` resta com'è.

**ID:** 16 caratteri esadecimali da `crypto/rand`. Restituito in `X-Request-ID` su tutte le risposte di `/v1/chat/completions`, errori compresi.

**ID del provider:**

- `send` legge `X-Request-Id` anche dalle risposte di errore prima di chiuderle, e lo conserva nel tentativo, riuscito o fallito.
- Verso il client, `X-Upstream-Request-ID` porta l'ID del provider la cui risposta viene inoltrata. Negli errori generati dal gateway è assente; gli ID dei tentativi falliti si leggono in `/stats` e nel log.
- `X-Request-Id` non copia più l'ID del provider: è un cambio di comportamento, da segnalare nel README.

**Flusso:**

- `server.track` avvolge solo `/v1/chat/completions`, all'esterno di `auth`. Crea la richiesta, scrive l'header, incrementa `inflight` (tutte le richieste logiche in corso, anche quelle poi rifiutate) e la mette nel contesto.
- Alla fine registra l'esito con `Registry.Finish`, anche dopo un panic `http.ErrAbortHandler`, che rilancia dopo la registrazione.
- Il proxy legge la richiesta con `metrics.RequestFrom(ctx)` e vi aggiunge tentativi, alias, esito e primo byte.
- Se il contesto non porta una richiesta, il proxy si comporta come oggi: i test esistenti restano validi.

**Usage** (pacchetto `proxy`): `tailBuffer.usage()` restituisce anche lo stato.

| Stato | Quando |
|---|---|
| `reported` | entrambi i conteggi presenti, anche se zero |
| `partial` | un solo conteggio, o un oggetto vuoto |
| `missing` | nessun oggetto `usage` non nullo nella finestra |

La richiesta somma solo i valori noti. Segna `partial` se non è `reported` un tentativo che potrebbe aver consumato token: risposta 2xx (completata, interrotta o annullata) oppure timeout `first_data` o `idle`. Non contano i rifiuti senza generazione: 4xx, 429, 5xx prima dei dati, timeout degli header, errori di rete prima della risposta, chiave mancante *[scelta di Claude]*. La copertura si calcola su tentativi 2xx completati, per `json` e `sse`: `{reported, total}`. La dashboard mostra "n.d." se `total` è 0.

**Metriche Prometheus nuove:**

| Metrica | Tipo | Label | Note |
|---|---|---|---|
| `gollm_client_requests_total` | counter | `alias`, `outcome` | `alias` è un alias configurato, `_passthrough` o `_none` (rifiuto prima di conoscerlo) |
| `gollm_failovers_total` | counter | `alias` | |
| `gollm_inflight_requests` | gauge | nessuna | |
| `gollm_usage_coverage_ratio` | gauge | `stream` (`json`, `sse`) | emessa solo con denominatore > 0 |

Un alias che sparisce con un reload tiene i suoi contatori fino al riavvio. Il numero di alias diversi è limitato a 200, poi `_other`, come per i target.

**`/stats` aggiunge:**

- `service`: `inflight`, conteggio per esito, failover, p95 della durata totale e del primo byte sugli ultimi 100 campioni, copertura, `window` con il numero di campioni;
- `requests`: le ultime 100 richieste logiche, la più recente prima, con i tentativi annidati;
- `evicted_requests`: quante richieste sono uscite dal registro.

I campi esistenti restano identici.

**F10:** flag `--access-log` (spento). A fine richiesta scrive una riga `slog` su stderr con messaggio `request` e attributi: `id`, `alias`, `client` (se noto; vuoto fino alla fase 4), `outcome`, `status`, `duration_ms`, `first_byte_ms`, `attempts`. Ogni tentativo è un attributo `attempt.N` con provider, modello, stato e classe.

**Dashboard:**

- nuova sezione "Servizio" in cima;
- "Richieste recenti" mostra le richieste logiche, con i tentativi in un `<details>` espandibile;
- gli stream interrotti dopo HTTP 200 hanno una classe visiva distinta;
- la tabella "429 recenti" resta.

## Lasciato a chi implementa

- La forma interna del contesto e dei campi non esportati.
- Il layout della sezione Servizio, purché ogni dato sia testo (`textContent`).

## Accettazione

- Quelle di F1, F2, F10 e F4 (punti 1 e 3) negli obiettivi.
- `make check` verde.
- `memtest` prima/dopo senza `incomplete stream`, con RSS di picco entro +2 MiB dalla baseline.
- `loadtest` con 10 client e letture di `/stats` ogni secondo, con throughput entro il 5% della baseline di fase 1.
