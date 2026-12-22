# Fase 4 · Routing e operatività (F3, F4, F8, F9, F11)

**Obiettivi di riferimento:** F3, F4 (punti 2 e 4), F8, F9 e F11 in [obiettivi](../../obiettivi.md). **Stato:** approvato dall'utente ("vai con tutto"); le scelte marcate *[scelta di Claude]* sono da verificare in lettura.

## Perché

Chi gestisce il gateway deve poter:

- cambiare provider senza toccare i client;
- sapere quando un alias non può rispondere;
- esporre il monitoraggio in rete senza regalarlo;
- distinguere le applicazioni che lo usano.

## Obiettivi

- Comportamento prevedibile quando tutti i target sono in cooldown o incompatibili con la richiesta.
- Accesso diretto `provider/modello` disattivabile.
- Cooldown mostrato uguale a quello del router.
- Nomi client legati alle chiavi.
- Monitoraggio protetto a richiesta.
- Header statici per provider.
- `/readyz`.

## Non obiettivi

- Catalogo automatico dei modelli.
- Retry di un 400 generico.
- Riscrittura degli eventi SSE.

## Anti-obiettivi

- Una capacità dedotta invece che dichiarata.
- Una chiave che compare in `/stats`, nei log o negli header verso un provider diverso.

## Approcci considerati

Per le capacità:

1. **Dichiarare solo ciò che un target non supporta, e riconoscere la richiesta con ricerche di byte sul corpo già letto (scelto).** Rispetta "una capacità non dichiarata rimane sconosciuta" e non decodifica i messaggi.
2. **Dichiarare ciò che un target supporta.** Un target senza dichiarazioni diventerebbe "incapace", contro gli obiettivi.

Per i client:

1. **Mappa `server.clients` nome → variabile d'ambiente, accanto alla chiave singola (scelto).** La modalità a chiave singola resta identica.
2. Un file di chiavi separato: un secondo formato da validare e ricaricare.

## Decisioni

**Configurazione nuova:**

| Campo | Default | Significato |
|---|---|---|
| `aliases.*.when_all_cooling` | `retry` | `retry`: comportamento attuale. `refuse`: nessun tentativo; 429 se tutti i target sono in cooldown per quota, 503 negli altri casi, con `Retry-After` alla prima scadenza (arrotondata per eccesso, minimo 1 s). |
| `aliases.*.targets[].unsupported` | `[]` | Valori ammessi `images` e `tools`. |
| `server.passthrough` | `true` | Se falso, `provider/modello` risponde 404 come un modello sconosciuto. |
| `server.clients` | assente | Mappa nome → `api_key_env`. |
| `server.protect_monitoring` | `false` | Protegge `/stats` e `/metrics`. |
| `providers.*.headers` | assente | Header statici. |

**Cooldown nel router** *[scelta di Claude]*:

- La chiave del cooldown diventa `router.Key{Provider, Model}`, non più l'intero `config.Target`, che con `unsupported` conterrebbe una slice e non sarebbe confrontabile. L'identità resta provider + modello, come da README.
- Il router conserva anche la causa (`rate_limit` o `error`), per decidere fra 429 e 503.
- Il router è la fonte del cooldown mostrato: `/stats` lo legge con `Router.Cooldowns()` per i target elencati. Per la riga aggregata `_other` il cooldown non si mostra.

**Precedenza per un alias vincolato** (`priority` senza failover) *[scelta di Claude: rispetta "rispettare la scelta esplicita"]*:

- Il gateway non passa mai a un altro target.
- Se il primo target è incompatibile, risponde `no_compatible_target`.
- Se è in cooldown e l'alias ha `refuse`, risponde 429 o 503.
- Con `retry`, prova il primo target come oggi.

**Capacità:**

- Una richiesta "usa tools" se il corpo ha un campo `tools` che è un array non vuoto.
- "Usa immagini" se un messaggio ha `content` di tipo array con una parte il cui `type` è `image_url`. Si decodificano solo `messages[].content[].type`, con struct minime, e un testo che contiene `image_url` non conta *[scelta di Claude]*.
- Il controllo avviene solo se almeno un target dell'alias dichiara `unsupported`.
- Se nessun target resta, la risposta è 400 con `no_compatible_target`, esito `rejected` e zero chiamate.

**Client:**

- Con `server.clients`, `auth` accetta la chiave singola (client vuoto) o una delle chiavi dei client, sempre a tempo costante su tutte.
- Due variabili con lo stesso valore, fra loro o con `server.api_key_env`, sono un errore all'avvio e al reload, senza mostrare i valori.
- Il nome finisce nella richiesta logica e nella label `client` di `gollm_client_requests_total`: un nome configurato, `_default` per la chiave singola o nessuna chiave, `_other` oltre 50 nomi.
- La validazione rifiuta nomi vuoti e due client sulla stessa variabile. Una variabile vuota all'avvio o al reload è un errore, come per `server.api_key_env`.

**F9:**

- `/stats` e `/metrics` accettano solo la chiave di `server.api_key_env`, non quelle dei client: un'applicazione non vede i dati delle altre.
- `/` resta pubblica e senza dati.
- La dashboard, ricevuto un 401, mostra un campo password. Conserva la chiave in `sessionStorage` e la invia come `Authorization: Bearer` a `/stats`.
- L'opzione attiva senza `server.api_key_env` è un errore di configurazione, come chiedono gli obiettivi.

**F8:**

- I nomi si validano come token HTTP.
- Sono rifiutati `Authorization`, `Content-Type`, `Content-Length`, `Host`, `Connection`, `Transfer-Encoding`, `Upgrade`, `Te`, `Trailer`, `Keep-Alive`, `Proxy-Authorization` e `Proxy-Connection`.
- I valori non compaiono in `/stats`, nei log o negli errori di validazione.
- Il client verso i provider non segue i redirect (`CheckRedirect` restituisce `http.ErrUseLastResponse`), così gli header e la chiave non raggiungono un'altra destinazione. Un 3xx è un tentativo fallito con classe `redirect`, riprovabile, con cooldown di errore *[scelta di Claude]*.

**F11:**

- `GET /readyz` è sempre libero.
- Risponde 200 `{"status":"ready"}` se ogni alias ha almeno un target con chiave presente e fuori cooldown.
- Altrimenti risponde 503 `{"status":"not_ready","aliases":[...]}`, con gli alias non serviti in ordine alfabetico.
- La risposta non contiene provider, modelli né chiavi.

**F4.2:**

- `metrics.Cooldown` tiene la scadenza più lunga, come `router.Cooldown`.
- `/stats` aggiunge per target `cooldown_active` (booleano) accanto al campo esistente.

**Messaggi di errore:**

- Gli errori generati dal gateway hanno un `code` stabile e l'ID richiesta nel messaggio.
- `all_targets_failed` conserva l'elenco dei tentativi, come da README.

## Lasciato a chi implementa

- Lo stile del campo password della dashboard.

## Correzioni dopo l'implementazione

- **Metrica per client:** l'utente non usa Prometheus, quindi `gollm_client_requests_total` resta senza label `client`. I conteggi per client stanno solo in `/stats` (`clients`) e nella dashboard.
- **Cooldown nelle metriche:** `metrics.Cooldown` registra l'ultimo cooldown come prima della fase, perché `AGENTS.md` vieta di cambiare il significato di `last_cooldown_until` e della metrica Prometheus. La scadenza effettiva, mai accorciata, è `cooldown_until` letto dal router.
- **Header vietati:** all'elenco si aggiungono `Accept-Encoding`, `Content-Encoding`, `Expect`, `Idempotency-Key`, `X-Idempotency-Key` e `X-Request-ID`.
- **`/readyz`:** un alias vincolato si giudica dal solo primo target.

## Accettazione

- Quelle di F3, F4, F8, F9 e F11 negli obiettivi.
- Cambio provider via reload durante uno stream, con la chiamata successiva sulla nuova config.
- Tutte le config di `examples/` e dei test esistenti continuano a caricarsi.
