# gollm

Un gateway LLM leggero in un singolo binario, `gollmd`, con un endpoint compatibile con l'API
OpenAI. I tuoi progetti conoscono solo un `base_url` e un nome logico di modello (**alias**);
quali provider usare, e in che ordine, lo decide la config del gateway.

```
progetto ──> gollmd ──> Groq
                   ├──> Google Gemini
                   ├──> OpenRouter
                   └──> Anthropic
```

Pensato per un Raspberry Pi 3: circa 12 MB di RAM a riposo, una sola dipendenza (il parser YAML).

## Installazione

Serve Go 1.27 o successivo.

```sh
make build                      # crea dist/gollmd per questa macchina
export GROQ_API_KEY=... GEMINI_API_KEY=... OPENROUTER_API_KEY=... ANTHROPIC_API_KEY=...
./dist/gollmd --config examples/gollmd.yaml
```

Se una chiave manca, il gateway parte lo stesso e lo segnala nei log.

### Chiavi da un file (`--env-file`)

Go non legge `.env` da solo. Per questo `gollmd` ha il flag `--env-file`:

```sh
cp example.env .env                    # compila i valori; .env è in .gitignore
./dist/gollmd --config examples/gollmd.yaml --env-file .env
```

Formato: una riga `CHIAVE=valore`, `#` per i commenti, `export` facoltativo, valori anche tra
apici (senza espansioni). Le variabili **già presenti nell'ambiente vincono** su quelle del file.
Il file si legge solo all'avvio: una chiave cambiata richiede il riavvio, non basta `SIGHUP`.
Un file mancante o con una riga errata dà exit code 2; l'errore indica la riga, mai il contenuto.

## Uso con l'SDK OpenAI

Cambia solo `base_url`:

```python
from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:8080/v1", api_key="unused")  # o la chiave del gateway
reply = client.chat.completions.create(
    model="fast",  # un alias, oppure "provider/modello"
    messages=[{"role": "user", "content": "Ciao!"}],
)
print(reply.choices[0].message.content)
```

`examples/smoke.py` prova elenco modelli, risposta normale e streaming contro i provider veri.

## Endpoint

| Endpoint | Cosa fa | Chiave |
|---|---|---|
| `POST /v1/chat/completions` | Inoltra la richiesta, anche in streaming SSE | sì, se è configurata una chiave del gateway o dei client |
| `GET /v1/models` | Elenca gli alias | sì, se è configurata una chiave del gateway o dei client |
| `GET /healthz` | Risponde `{"status":"ok"}` | no |
| `GET /readyz` | 200 `{"status":"ready"}` se ogni alias ha almeno un target raggiungibile con la chiave presente e fuori cooldown, altrimenti 503 (vedi [Prontezza](#prontezza-readyz)) | no |
| `GET /stats` | Riepilogo del servizio, contatori, richieste recenti e 429 in JSON | solo quella del gateway, con `server.protect_monitoring` |
| `GET /metrics` | Formato testuale Prometheus | solo quella del gateway, con `server.protect_monitoring` |
| `GET /` | Pagina web che interroga `/stats` ogni 2 secondi: riepilogo del servizio, applicazioni, provider, modelli, 429 e richieste recenti con i tentativi espandibili. Se `/stats` è protetto chiede la chiave del gateway | no |

### Prontezza (`/readyz`)

`GET /healthz` dice che il processo risponde; `GET /readyz` dice se può servire i suoi alias.
Risponde 200 `{"status":"ready"}` se ogni alias ha almeno un target raggiungibile con la chiave
presente e fuori cooldown, altrimenti 503 con gli alias non serviti in ordine alfabetico:

```json
{"status":"not_ready","aliases":["fast"]}
```

La chiave è presente se la variabile di `api_key_env` non è vuota; un provider senza `api_key_env`
non ne richiede. `unsupported` non conta. Per un alias `priority` senza `failover` conta solo il
primo target, l'unico che le sue richieste possono raggiungere; per gli altri alias contano tutti i
target dell'elenco. Il 503 per cooldown rientra da solo alla scadenza, anche senza nuove richieste, e
compare anche per gli alias con `when_all_cooling: retry`, che intanto continuano a provare. Non
serve una chiave, nemmeno con `server.protect_monitoring`, e la risposta non nomina provider,
modelli o variabili. Il gateway non chiama i provider per rispondere.

### ID di richiesta (`X-Request-ID`)

Ogni risposta di `POST /v1/chat/completions`, errori compresi (401 e 413 per esempio), porta in
`X-Request-ID` un ID di 16 caratteri esadecimali generato dal gateway. È lo stesso che compare in
`/stats` e nel log per richiesta; un `X-Request-ID` inviato dal client viene ignorato.
Il messaggio di ogni errore generato dal gateway su quell'endpoint finisce con
`(request <ID>)`, con lo stesso ID: basta copiare il messaggio per ritrovare la richiesta.

Quando inoltra la risposta di un provider che manda `X-Request-Id`, il gateway lo riporta in
`X-Upstream-Request-ID`, tagliato a 128 byte senza spezzare un carattere UTF-8: lo stesso valore
che finisce in `/stats` e nel log, che così restano limitati anche con un provider che manda ID
enormi. Negli errori generati dal gateway l'header manca: gli ID dei tentativi falliti si leggono
in `/stats` e nel log.

> **Attenzione, cambio di comportamento:** `X-Request-Id` non contiene più l'ID del provider ma
> quello del gateway (i nomi degli header non distinguono maiuscole e minuscole). Chi usava quel
> valore per chiedere assistenza al provider deve leggere `X-Upstream-Request-ID`.

## Configurazione

File YAML, indicato con `--config` o con la variabile `GOLLM_CONFIG`. L'esempio completo è in
[`examples/gollmd.yaml`](examples/gollmd.yaml).

```yaml
providers:
  groq:
    base_url: https://api.groq.com/openai/v1
    api_key_env: GROQ_API_KEY     # nome della variabile, mai la chiave
    # include_usage: true
aliases:
  fast:
    strategy: priority            # priority (default) | round-robin
    failover: true                # default false
    targets:
      - {provider: groq, model: openai/gpt-oss-20b}
```

| Campo | Default | Significato |
|---|---|---|
| `server.api_key_env` | nessuno | Variabile con la chiave richiesta su `/v1/*`. Se è indicata ma vuota, il gateway non parte. |
| `server.max_body_bytes` | 10 MiB | Oltre questa soglia risponde 413. |
| `server.max_concurrent` | `0` (nessun limite) | Richieste di chat attive oltre le quali risponde subito 503 `gateway_busy` (`server_error`, `Retry-After: 1`), senza contattare i provider. Contano solo quelle autenticate; un reload che abbassa il limite non interrompe quelle in corso. Non può essere negativo. Questo rifiuto, come il 401 della chiave errata, arriva subito anche a un client che sta ancora inviando il corpo; se la richiesta ha un corpo, la risposta chiude la connessione. |
| `server.body_timeout` | `30s` | Tempo massimo per ricevere il corpo della richiesta, da quando è ammessa. Allo scadere risponde 408 `body_timeout`, chiude la connessione e libera il posto. Deve essere positivo. |
| `server.clients` | assente | Mappa nome → variabile con la chiave di quel client, per esempio `clients: {app1: APP1_KEY}`. Le richieste fatte con quella chiave portano il nome del client (vedi [Sicurezza](#sicurezza)). La chiave di `server.api_key_env`, se c'è, resta valida. Una variabile vuota, o due variabili con la stessa chiave, impediscono l'avvio e il reload. |
| `server.protect_monitoring` | `false` | Se `true`, `/stats` e `/metrics` accettano solo la chiave di `server.api_key_env`, che diventa obbligatoria: senza chiave, con una chiave errata o con quella di un client rispondono 401 `invalid_api_key`. `/healthz`, `/readyz` e la pagina web restano liberi; la pagina chiede la chiave (vedi [Sicurezza](#sicurezza)). |
| `server.passthrough` | `true` | Se `false`, un nome `provider/modello` riceve 404 `model_not_found`, la stessa risposta di un modello sconosciuto, senza chiamare nessun provider: si usano solo gli alias. |
| `timeouts.stream_header` | `30s` | Attesa degli header, richieste in streaming. |
| `timeouts.header` | `120s` | Attesa degli header, richieste non in streaming. |
| `timeouts.first_data` | `30s` | Attesa dopo gli header fino al primo dato: in una risposta SSE (`text/event-stream`) il primo evento `data:`, altrimenti il primo byte del corpo, anche nelle risposte non in streaming. Deve essere positivo. |
| `timeouts.idle` | `0s` (spento) | Silenzio massimo del provider fra due letture durante l'inoltro. Il tempo speso a scrivere al client non conta. Non può essere negativo. |
| `cooldown.rate_limit` | `60s` | Dopo un 429 senza `Retry-After`. |
| `cooldown.error` | `15s` | Dopo errore di rete, timeout (compreso `idle timeout`), 5xx, 3xx (redirect), un errore dentro una risposta 200 (`upstream stream error`) o `no data before limit`. `0s` lo disattiva. |
| `aliases.*.when_all_cooling` | `retry` | Cosa fare quando nessuna destinazione utilizzabile è fuori cooldown: `retry` ci prova comunque, `refuse` risponde subito `all_targets_cooling` (vedi [Strategia e failover](#strategia-e-failover)). |
| `aliases.*.targets[].unsupported` | `[]` | Capacità che quella destinazione non supporta: `images`, `tools`. Una capacità non dichiarata resta sconosciuta e la destinazione la riceve (vedi [Capacità dichiarate](#capacità-dichiarate)). |
| `providers.*.headers` | assente | Mappa nome → valore di header statici inviati a ogni richiesta verso quel provider, per esempio `headers: {X-Title: gollm}`. I nomi devono essere token HTTP, senza ripetizioni (maiuscole e minuscole non contano), e i valori senza caratteri di controllo (salvo la tabulazione). Non si possono impostare, qualunque sia la scrittura, `Authorization`, `Content-Type`, `Content-Length`, `Host`, `Connection`, `Transfer-Encoding`, `Upgrade`, `Te`, `Trailer`, `Keep-Alive`, `Proxy-Authorization`, `Proxy-Connection`, `Accept-Encoding` (il gateway inoltra le risposte senza decomprimerle), `Idempotency-Key` e `X-Idempotency-Key` (la stessa chiave su richieste indipendenti farebbe restituire al provider una risposta precedente, o rifiutare le successive) `X-Request-ID` (un provider che lo rimanda indietro ne copierebbe il valore in `/stats`, nel log e in `X-Upstream-Request-ID`), `Content-Encoding` ed `Expect` (il corpo e il suo invio li decide il gateway). I valori non compaiono in log, `/stats` o errori di validazione, che nominano solo l'header. |
| `providers.*.include_usage` | `false` | Aggiunge `stream_options.include_usage` alle richieste in streaming. |
| `providers.*.timeouts` | assente | Gli stessi campi di `timeouts`, solo per quel provider: ogni campo assente eredita quello globale, con le stesse regole; `idle: 0s` esplicito spegne l'idle per quel provider. Esempio: `timeouts: {first_data: 90s}`. |

I campi sconosciuti sono un errore, così un refuso non passa inosservato. I nomi di alias e
provider non possono contenere `/`. Un nome di modello che non è un alias configurato (passthrough
o sconosciuto) oltre 256 byte riceve 400 `model_too_long`.

> **Attenzione, cambio di comportamento:** `first_data` è attivo di default a 30s. Un provider che
> invia subito gli header e il primo token dopo più di 30 secondi prima funzionava, ora il
> tentativo fallisce (con failover, se configurato). Vale anche per le risposte non in streaming,
> dove conta il primo byte del corpo: un modello lento a generare una risposta intera ricade qui.
> Per quei modelli alza il valore.

Nelle risposte SSE i commenti e le righe vuote non sono dati: il gateway li trattiene, fino a
64 KiB, e li inoltra insieme al primo evento. Oltre il limite il tentativo fallisce con causa
`no data before limit`. Una risposta 2xx che finisce senza dati fallisce con causa
`no data before end`: si passa alla destinazione successiva, senza cooldown. Come prevede SSE,
una riga finisce con LF, CR o CRLF, e un BOM UTF-8 all'inizio dello stream viene ignorato.

### Strategia e failover

| Strategia | `failover: false` | `failover: true` |
|---|---|---|
| `priority` | Sempre la prima destinazione; se è in cooldown decide `when_all_cooling`. | Dalla prima disponibile, scendendo nella lista. |
| `round-robin` | Una destinazione a turno, saltando quelle in cooldown. | Come a sinistra, ma se fallisce prova le altre. |

Se tutte le destinazioni sono in cooldown, con `when_all_cooling: retry` (default) il gateway ci
prova comunque: con `failover: true` le prova tutte, altrimenti solo quella di turno (per
`priority`, la prima). Con `refuse` il gateway non chiama nessun provider e risponde subito con codice
`all_targets_cooling`: `429` se sono tutte in cooldown per quota (429), altrimenti `503`, con
`Retry-After` alla prima scadenza (in secondi, per eccesso, minimo 1).

Un alias `priority` senza failover è vincolato alla prima destinazione: non passa mai a un'altra,
quindi con `refuse` contano solo il cooldown e la causa della prima.

#### Capacità dichiarate

Una destinazione può dichiarare cosa non supporta con `unsupported: [images, tools]`. Prima di
strategia e cooldown il gateway toglie le destinazioni che non possono servire la richiesta:

- una richiesta **usa `tools`** se il campo `tools` è un array non vuoto (`"tools": []` non conta);
- **usa `images`** se un messaggio ha `content` di tipo array con una parte di `type`
  `image_url`. Si leggono solo i tipi delle parti: un testo che contiene `image_url` non conta.

Il controllo avviene solo se almeno una destinazione dell'alias dichiara `unsupported`; per gli
altri alias e per i nomi `provider/modello` il corpo non viene esaminato. Il cooldown e
`when_all_cooling` considerano solo le destinazioni compatibili. Con `round-robin` le destinazioni
compatibili si alternano, e le richieste con esigenze diverse (immagini, tools, entrambe, nessuna)
hanno turni separati, così una non sbilancia l'altra. Se non ne resta nessuna, il
gateway risponde `400` con codice `no_compatible_target` (`invalid_request_error`), senza chiamare
nessun provider. Un alias vincolato (`priority` senza failover) con la prima destinazione
incompatibile risponde `no_compatible_target`: non passa alla seconda.

- **Si passa alla successiva** con errore di rete, timeout (degli header o del primo dato),
  3xx (vedi [Sicurezza](#sicurezza)), 401, 403, 404, 408, 429, 5xx, risposta 2xx senza dati e chiave mancante.
- **Gli altri stati** (400 in particolare) tornano al client così come arrivano. Anche il `402`
  (credito esaurito, usato da OpenRouter) rientra in questo caso e **non** fa scattare il failover.
- **Se falliscono tutti**, il client riceve `429` con `Retry-After` se erano tutti 429, `504` se
  erano tutti timeout, altrimenti `502`, con l'elenco dei tentativi.

Il cooldown riguarda la coppia **provider + modello**.

### Anthropic (Claude)

Il provider `anthropic` dell'esempio usa l'[endpoint compatibile con OpenAI](https://platform.claude.com/docs/en/cli-sdks-libraries/libraries/openai-sdk)
di Anthropic: basta `ANTHROPIC_API_KEY`. Non è in nessun alias, perché è a pagamento: si chiama con
`model="anthropic/claude-sonnet-5-6"` (o `claude-opus-5-6`, `claude-haiku-5-5`), quindi non compare
in `GET /v1/models`. Con `server.passthrough: false` va messo in un alias.

Limiti dell'endpoint, secondo la documentazione di Anthropic al 2026-12-23:

- con Claude 4.7 e successivi, `temperature` sotto 1 o `top_p` diverso da 0.99 ricevono `400`;
- `response_format` accetta solo `json_schema` con `strict: true`: `json_object` e `text`
  ricevono `400`;
- `reasoning_effort` e il campo `strict` dei tool sono ignorati;
- non c'è il prompt caching;
- Anthropic lo presenta come pensato per provare i modelli, non per la produzione.

Il `400` non fa scattare il failover: in un alias con più provider torna al client. Se la chiave
richiede di scegliere il workspace, aggiungi al provider
`headers: {anthropic-workspace-id: <id>}`.

### `include_usage`: perché è spento

Senza questo campo molti provider non inviano i token in streaming: i contatori dei token li
contano come zero, e il dato risulta mancante (`usage`, `usage_partial` e copertura, descritti in
[Cosa contano le metriche](#cosa-contano-le-metriche)). Accenderlo ha due rischi:

- un provider che non lo riconosce può rispondere `400`, che **non** fa scattare il failover;
- il client riceve un chunk finale in più, con `choices` vuoto.

Se il client invia già `stream_options`, il gateway non lo modifica.

### Ricarica a caldo

```sh
kill -HUP <pid>          # oppure: systemctl reload gollmd
```

Le richieste in corso continuano con la config con cui sono partite. Se il nuovo file è errato
resta attiva la config precedente. Contatori e cooldown non si azzerano. L'indirizzo di ascolto
non cambia, e le variabili d'ambiente di un processo avviato nemmeno: per una chiave nuova serve
un riavvio.

### Log per richiesta (`--access-log`)

Con `--access-log` (spento di default) ogni richiesta a `/v1/chat/completions`, quando finisce,
scrive su stderr una riga `msg=request` con `id` (lo stesso di `X-Request-ID`), `alias`
(`_passthrough` per una richiesta `provider/modello`, vuoto se la richiesta è stata rifiutata
prima di conoscerlo: chiave errata, corpo non valido, modello sconosciuto), `client`
(il nome del client, vuoto per la chiave del gateway o senza chiavi), `outcome`, `status`, `duration_ms`, `first_byte_ms` (`<nil>` se al client non è
stato scritto nulla), il numero di tentativi (`attempts`) e, per ognuno, `attempt.N.provider`,
`.model`, `.status`, `.class` e `.upstream_id`. La riga non contiene prompt, risposte o corpi
d'errore. L'unico valore preso dagli header è `attempt.N.upstream_id`, l'`X-Request-Id` del
provider, utile per chiedere assistenza anche sui tentativi falliti.

## Sicurezza

- Le chiavi stanno solo nelle variabili d'ambiente. Non compaiono in log, `/stats` o `/metrics`.
- L'ascolto di default è `127.0.0.1:8080`.
- Se ascolti sulla rete (`--listen 0.0.0.0:8080`) configura `server.api_key_env`. Di default
  `/stats`, `/metrics` e la pagina web restano aperti: mostrano provider, modelli e conteggi, mai
  chiavi o contenuti.
- Con `server.protect_monitoring: true` `/stats` e `/metrics` accettano solo la chiave di
  `server.api_key_env` (`Authorization: Bearer`), confrontata a tempo costante; la chiave di un
  client riceve 401, come una chiave errata. Queste richieste non finiscono fra le richieste
  recenti. `/healthz` e `/readyz` restano liberi, e così la pagina web, che non contiene dati: su un 401 di
  `/stats` mostra un modulo con la chiave e smette di interrogare. La chiave inserita resta nel
  `sessionStorage` della scheda (`gollmd-key`), o solo in memoria se il browser nega lo storage,
  e parte come `Authorization: Bearer`; se viene rifiutata, o contiene caratteri che un header
  non ammette, la pagina la cancella e mostra di nuovo il modulo.
- Con `server.clients` ogni applicazione ha la sua chiave e il suo nome: `auth` accetta la
  chiave di `server.api_key_env` (richiesta senza nome, contata come `_default`) o quella di un
  client, confrontandola a tempo costante con tutte le chiavi configurate, senza fermarsi alla
  prima uguale. Il confronto avviene fra digest SHA-256, così il tempo non rivela nemmeno la
  lunghezza di una chiave, e una chiave vuota non è mai valida. Senza `server.api_key_env` e senza `server.clients` l'accesso resta libero.
- Un nome di client non può essere vuoto, contenere `/` o iniziare con `_` (riservato a
  `_default` e `_other`). Due client sulla stessa variabile, o un client sulla variabile di
  `server.api_key_env`, sono un errore di configurazione. Due variabili diverse con la stessa
  chiave, fra client o con `server.api_key_env`, fanno fallire avvio e reload: una chiave deve
  indicare un solo client. I messaggi nominano le variabili, mai i valori.
- Il gateway non segue i redirect dei provider, così la chiave e gli header configurati non
  raggiungono un'altra destinazione. Una risposta 3xx è un tentativo fallito, con classe
  `redirect` e cooldown `cooldown.error`, e si passa alla destinazione successiva (se l'alias ha
  `failover`); il suo corpo e il suo `Location` vengono scartati. Se un provider ha cambiato
  indirizzo, aggiorna `base_url`.
- Il gateway parla HTTP. Fuori da una rete fidata mettici davanti un proxy con TLS.

## Contratto del sottoprocesso

Utile per systemd e per il futuro wrapper Python.

```sh
gollmd --config config.yaml --listen 127.0.0.1:0    # porta 0 = una porta libera
```

1. Quando è pronto scrive su **stdout** una sola riga JSON:
   `{"address":"127.0.0.1:54321","event":"ready","pid":1234,"port":54321,"version":"..."}`
2. I log vanno solo su **stderr**. Chi lancia il processo deve leggerli o scartarli, altrimenti
   un pipe pieno lo blocca.
3. `GET /healthz` risponde `200 {"status":"ok"}`.
4. `SIGHUP` ricarica la config. `SIGTERM` e `SIGINT` smettono di accettare connessioni e
   attendono fino a 30 secondi le richieste in corso. Un secondo segnale termina subito.

| Codice d'uscita | Significato |
|---|---|
| `0` | Chiusura normale (anche se dopo 30 s ha dovuto interrompere delle richieste) |
| `1` | Errore di esecuzione, per esempio porta occupata |
| `2` | Flag, file `--env-file` o configurazione non validi |

Su Windows i segnali Unix non esistono: `SIGHUP` non è utilizzabile e la chiusura con
`terminate()` non è graceful.

## Raspberry Pi 3

Cross-compila dal tuo computer. I binari sono statici e non richiedono nulla sul Pi.

```sh
make dist
# Raspberry Pi OS a 64 bit: gollmd-linux-arm64 ; a 32 bit: gollmd-linux-armv7
scp dist/gollmd-linux-arm64 pi@raspberrypi:/tmp/gollmd
```

Sul Pi:

```sh
sudo install -m 755 /tmp/gollmd /usr/local/bin/gollmd
sudo install -d /etc/gollmd
sudo install -m 644 gollmd.yaml /etc/gollmd/config.yaml
sudo install -m 600 gollmd.env /etc/gollmd/env           # parti da deploy/gollmd.env.example
sudo install -m 644 gollmd.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now gollmd
```

## Consumo di memoria

Misurato su macOS arm64 (RSS, mediana di 5 esecuzioni) con 50 stream concorrenti contro un finto
upstream:

| Scenario | RSS |
|---|---|
| A riposo | 12 MB |
| 50 stream, prompt da 4 KB | 26 MB |
| 50 stream, prompt da 200 KB | 54 MB (53–55) |
| 50 stream, prompt da 200 KB, `GOMEMLIMIT=48MiB` | 52 MB (51–52) |
| 50 stream, prompt da 200 KB, `GOGC=50` | 50 MB (50–52) |
| 50 stream, prompt da 200 KB, `GOGC=20` | 47 MB (46–47) |

L'obiettivo di 30 MB è rispettato con prompt normali, **non** con 50 prompt molto grandi insieme,
perché le richieste passano per la memoria per essere riscritte. La fase 3 ha ridotto le copie del
corpo (−39% di byte allocati per una richiesta da 200 KB con due tentativi) e libera il corpo
inoltrato appena l'upstream risponde, invece che a fine stream. Il picco da 200 KB però resta
sopra i 50 MB senza impostazioni del runtime, perché si forma mentre le richieste vengono lette e
riscritte, prima dello stream: su macOS il criterio di uscita della fase 3 non è raggiunto, sul
Pi sì (vedi sotto). I dettagli sono in
[`docs/misure/baseline.md`](docs/misure/baseline.md).

Due variabili d'ambiente del runtime Go scambiano memoria con CPU. Con 50 client e prompt da
200 KB, rispetto al default, la CPU del gateway sale così:

- `GOGC` (default 100) fa lavorare il GC più spesso: `GOGC=50` costa circa il 14% di CPU in più,
  `GOGC=20` circa il 53%. Vale sempre, anche quando la memoria è lontana dal limite.
- `GOMEMLIMIT` è un limite morbido sulla memoria gestita dal runtime Go (heap, stack e memoria non
  ancora restituita al sistema): il GC lavora di più solo quando questa gli si avvicina, quindi a
  carico normale costa poco (nella stessa prova la CPU non cambia). La RSS può superarlo, perché
  comprende anche il binario e la memoria esterna a Go.

`deploy/gollmd.service` imposta `GOMEMLIMIT=48MiB` come protezione per il Pi (1 GB di RAM): vicino
al limite il GC raccoglie prima e restituisce memoria al sistema più in fretta. Non serve a far
rientrare la misura nei 50 MB: le soglie si verificano senza. Il limite però non libera i dati
vivi: se le richieste in corso da sole lo superano, il processo cresce lo stesso. Il picco lo
limitano solo `server.max_concurrent` e `server.max_body_bytes`: con 50 prompt da 1 MB la RSS
arriva a 163 MB senza limite e a 54 MB con `max_concurrent: 10`. Sul Pi, con `MemoryMax=96M` nel
servizio, è `max_concurrent` che evita l'arresto per memoria esaurita sotto molti prompt grandi
insieme. Lascia `GOGC` al default; abbassalo (`Environment=GOGC=50` nel servizio) solo se la
memoria conta più della CPU. Dopo un picco la RSS scende lentamente: 30 secondi dopo la prova non
è ancora calata. Sul Raspberry Pi 3 (aarch64, mediana di 5) i valori sono più bassi: 7 MB a riposo,
18 MB con 50 stream da 4 KB, 43 MB con 50 stream da 200 KB, 33 MB con `GOMEMLIMIT=48MiB`, 42 MB
nella prova di pressione con `max_concurrent: 10`.

```sh
GOOS=linux GOARCH=arm64 go build -o dist/memtest ./tools/memtest   # poi copialo sul Pi
./memtest -bin /usr/local/bin/gollmd
```

`memtest` misura anche le risposte non in streaming (`-mode json`, il default è `sse`) ed esce con
codice 1 se una risposta accettata non è completa. `-extra-yaml` aggiunge testo alla configurazione
generata, come in `loadtest`; i 503 `gateway_busy` contano come rifiutati, non come errori.
`-recover 30s` misura la RSS anche 30 secondi dopo la prova. La prova di pressione:

```sh
./memtest -bin /usr/local/bin/gollmd -prompt 1048576 -recover 30s \
  -extra-yaml 'server: {max_body_bytes: 4194304, max_concurrent: 10}'
```

`tools/loadtest` misura richieste/s, latenze e ritardo aggiunto dal gateway rispetto
all'accesso diretto a un finto upstream: `go run ./tools/loadtest -bin dist/gollmd`. Le opzioni
le elenca `go run ./tools/loadtest -h`; il significato dei risultati è nel commento in testa a
`tools/loadtest/main.go`. Esce con codice 1 se una risposta è incompleta e, negli scenari `fail429` e
`timeout`, se una richiesta al gateway non è passata prima dal provider che fallisce. I valori di
partenza sono in [`docs/misure/baseline.md`](docs/misure/baseline.md).

## Sviluppo

Il [piano di miglioramento](docs/obiettivi.md) descrive gli obiettivi di prestazioni e funzionalità, le priorità e le prove di accettazione.

```sh
make check    # gofmt, go vet, go test -race
make hooks    # installa gli hook di git (serve uv)
```

Gli hook usano [prek](https://github.com/j178/prek) con `.pre-commit-config.yaml` e applicano
in locale le stesse regole della CI:

- a ogni commit: spazi finali, fine dei file, sintassi YAML, `gofmt` e `go vet`;
- sul messaggio: deve iniziare con un gitmoji e non può contenere `Co-authored-by`;
- prima del push: `make check`.

La CI (`.github/workflows/ci.yml`) esegue `make check` e `make dist` su ogni pull request e
su ogni push.

### Rilasci

Un push su `main` avvia il rilascio (`.github/workflows/release.yml`), con
[python-semantic-release](https://python-semantic-release.readthedocs.io/) configurato in
`releaserc.toml`. I gitmoji dei commit dall'ultimo tag decidono se esce una versione, e quale:

| Gitmoji | Versione |
|---|---|
| 💥 | major (minor finché la versione è sotto 1.0.0) |
| ✨ | minor |
| 🐛 🚑️ 🩹 ⚡️ 🔒️ 📦 🔥 ⏪️ | patch |
| gli altri (📝 🔧 👷 ♻️ ✅ …) | nessuna |

Il rilascio crea il commit `🔧 Release vX.Y.Z`, che aggiorna solo `CHANGELOG.md`, e il tag
`vX.Y.Z`. Poi compila con `make dist` il codice del tag e allega alla
[release su GitHub](https://github.com/alessiogilardi/gollm/releases) i binari e il file
`SHA256SUMS` (`.github/workflows/release-assets.yml`). Il binario riporta la versione del tag
nella riga `ready`. Se la compilazione o il caricamento falliscono, la versione esiste già senza
binari: si ripara avviando a mano il workflow "Release assets" con il tag, che sostituisce i
file già caricati. Meglio non rilanciare l'esecuzione di "Release" fallita: entra nella coda dei
rilasci e può prendere il posto di un push più recente. Per verificare i file scaricati:

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

La prossima versione, senza rilasciare nulla:

```sh
uvx --from python-semantic-release==10.7.0 semantic-release -c releaserc.toml --noop version --print
```

```
cmd/gollmd/        avvio, flag, riga "ready", segnali
internal/envfile/  lettura dei file .env
internal/config/   lettura YAML, validazione, default
internal/router/   alias, strategie, cooldown
internal/proxy/    chiamate ai provider, failover, streaming
internal/metrics/  contatori, latenze, richieste recenti, Prometheus
internal/server/   endpoint, autenticazione, pagina web
```

## Decisioni di progetto

**Go e libreria standard.** Un binario statico, senza runtime da installare, con un server HTTP
di qualità già incluso. `internal/` impedisce che altri moduli dipendano dai pacchetti interni,
che così si possono cambiare liberamente.

**YAML, unica dipendenza (`go.yaml.in/yaml/v4`).** La config si scrive a mano: i commenti e la
leggibilità valgono una dipendenza. È il modulo mantenuto dall'organizzazione YAML.

**Binario `gollmd`.** Esistono già altri progetti Go chiamati `gollm`; la `d` indica un servizio.

**Corpo della richiesta inoltrato com'è.** Il gateway lo legge come mappa di campi e cambia solo
`model` (ed eventualmente `stream_options`). I parametri nuovi delle API passano senza
aggiornare il gateway.

**Timeout per fase.** Un timeout totale troncherebbe gli stream lunghi, quindi ogni attesa ha il
suo limite: gli header (`header`, `stream_header`), il primo dato (`first_data`) e il silenzio
durante l'inoltro (`idle`). La lettura dei corpi di errore che portano al failover si ferma dopo
2 secondi. `idle` è spento di default: attivarlo di default interromperebbe gli stream lenti di
chi aggiorna senza cambiare la config. Quando scatta, con causa `idle timeout`, il gateway chiude la
connessione senza failover.

**Failover solo prima del primo byte.** Dopo, stato e parte della risposta sono già al client:
accodare l'output di un altro modello produrrebbe una risposta corrotta. Prima di rispondere il gateway
legge fino al primo dato: in una risposta SSE fino al primo evento `data:`, trattenendo commenti
e righe vuote fino a 64 KiB; altrimenti il primo blocco del corpo. Così una connessione che cade
o tace subito può ancora essere recuperata. Se lo stream si interrompe dopo, chiude la connessione, così il client non scambia
una risposta monca per completa.

**Errori dentro una risposta 2xx.** Un oggetto `"error"` di primo livello in una riga `data:`, o
in un corpo JSON, conta come tentativo fallito (`upstream stream error`) e mette la destinazione
in cooldown; il corpo arriva al client invariato. Il gateway cerca solo nella coda che conserva,
almeno gli ultimi 16 KiB (fino a 32 KiB): un errore seguito da più dati, o in un corpo JSON più
grande della coda, può non essere rilevato.

**Errori del gateway invece di quelli del provider.** Un 401 di Groq inoltrato al client
sembrerebbe una chiave del gateway sbagliata. I corpi d'errore dei provider non vengono
riportati, perché possono contenere dettagli sull'account.

**Cooldown per provider + modello.** I limiti sono spesso per modello. Un breve cooldown anche
su timeout e 5xx evita che ogni richiesta aspetti un provider bloccato.

**Failover spento di default.** Il cambio automatico di provider è una scelta esplicita per alias.

**Token letti dalla coda della risposta.** Si conservano solo gli ultimi KB, senza analizzare il
contenuto: poca memoria e nessuna attesa aggiunta allo stream.

**Metriche in RAM, limitate.** Ultimi 100 tentativi, ultimi 100 429, 100 campioni di latenza per
destinazione, al massimo 200 destinazioni (i nomi passthrough arrivano dai client). Per le
richieste logiche: le ultime 100, 100 campioni di durata totale e di primo byte, al massimo 200
valori della label `alias`. Niente database e nessuna scrittura sulla SD.

**Ricarica con puntatore atomico.** La config non viene mai modificata: se ne costruisce una nuova
e si scambia il puntatore. Nessun lock sul percorso delle richieste.

### Cosa contano le metriche

Una **richiesta** è una chiamata del client a `POST /v1/chat/completions`, contata da prima
dell'autenticazione; un **tentativo** è una chiamata a un provider. Una richiesta con failover è
una sola richiesta con due tentativi, una rifiutata dal gateway ha zero tentativi.

`gollm_requests_total`, `gollm_errors_total` e le altre metriche con label `provider` e `model`
contano i **tentativi**: una chiamata con failover ne conta due. La loro latenza è la durata
totale, stream compreso. Se il client se ne va prima della risposta del provider, il tentativo
non entra in questi contatori (entra solo nella richiesta); se se ne va durante l'inoltro, ci
entra senza errore, con due eccezioni: uno stato inoltrato pari o superiore a 400 conta comunque
in `gollm_errors_total`, e se il client se ne va dopo un errore dentro lo stream già inoltrato il
tentativo resta `stream_error`, con errore e cooldown, e la richiesta resta `interrupted`.

Ogni richiesta finita ha un solo esito:

| Esito | Quando |
|---|---|
| `success` | risposta completata |
| `rejected` | rifiuto locale, senza tentativi: chiave errata, corpo non valido, modello sconosciuto o troppo lungo (`model_too_long`), corpo non arrivato in tempo (`body_timeout`), limite di concorrenza raggiunto (`gateway_busy`), destinazioni tutte in cooldown (`all_targets_cooling`), nessuna destinazione compatibile (`no_compatible_target`) |
| `upstream_error` | tutte le destinazioni fallite, oppure uno stato che non fa scattare il failover (per esempio 400) inoltrato dal provider |
| `timeout` | tutte le destinazioni fallite per timeout |
| `canceled` | il client se ne va prima della fine, anche mentre invia il corpo (riceve comunque il 400 `bad_body`, se può ancora leggere); il tentativo in corso, se c'è, è registrato senza errore, salvo uno stato inoltrato pari o superiore a 400, che conta in `gollm_errors_total`. Un client che chiude dopo l'ultimo byte di una risposta completa non la rende `canceled`: resta `success` se lo stato è 2xx, `upstream_error` se è un 4xx inoltrato. Lo stesso dopo un errore dentro lo stream già inoltrato: resta `interrupted` |
| `interrupted` | risposta fallita dopo l'invio dello stato: stream interrotto, `idle timeout` o errore dentro una risposta 2xx |

Le metriche Prometheus delle richieste:

| Metrica | Tipo | Label | Significato |
|---|---|---|---|
| `gollm_client_requests_total` | counter | `alias`, `outcome` | Richieste finite |
| `gollm_failovers_total` | counter | `alias` | Richieste che hanno avviato un secondo tentativo, contate quando parte |
| `gollm_inflight_requests` | gauge | nessuna | Richieste in corso, comprese quelle che poi verranno rifiutate |
| `gollm_admitted_requests` | gauge | nessuna | Richieste di chat ammesse e in corso: autenticate ed entro `server.max_concurrent` (contate anche senza limite) |
| `gollm_usage_coverage_ratio` | gauge | `stream` (`json`, `sse`) | Quota, dall'avvio, delle risposte 2xx completate che hanno comunicato entrambi i conteggi dei token; la serie manca finché non ce n'è nessuna. La label segue il formato della risposta, non il campo `stream` della richiesta: un provider che risponde JSON a una richiesta in streaming conta in `json` |

La label `alias` è un alias configurato, oppure `_passthrough` (richiesta `provider/modello`),
`_none` (rifiutata prima di conoscere l'alias) o `_other`, che raccoglie i nuovi nomi oltre i 200
valori diversi. Un alias tolto con un reload conserva i suoi contatori fino al riavvio. Gli ID di
richiesta non compaiono mai nelle label.

Nessuna metrica Prometheus ha una label `client`: i conteggi per client si leggono solo in
`/stats` (campo `clients`) e nella dashboard.

I token di una richiesta sono la somma dei soli conteggi noti. Ogni tentativo dice in `usage` se
il provider li ha comunicati entrambi (`reported`), solo in parte (`partial`, anche con un oggetto
`usage` vuoto) o per nulla (`missing`). La richiesta ha `usage_partial: true` se un tentativo che
può aver consumato token (risposta 2xx, `timeout_first_data`, `timeout_idle`) non è `reported`.

### Cosa aggiunge `/stats`

Accanto ai campi di sempre (`uptime_seconds`, `providers`, `targets`, `recent`, `rate_limits`):

| Campo | Contenuto |
|---|---|
| `service` | `inflight`, `outcomes` (richieste per esito), `failovers`, `p95_total_ms` e `p95_first_byte_ms` sugli ultimi 100 campioni, `window` (campioni dietro a `p95_total_ms`), `usage_coverage` (`json` e `sse`, ciascuno `{reported, total}`) |
| `requests` | le ultime 100 richieste finite, la più recente prima: `id`, `time`, `alias`, `client` (il nome del client, assente per la chiave del gateway o senza chiavi), `stream`, `outcome`, `reason` (il codice di un rifiuto locale), `status`, `duration_ms`, `first_byte_ms` (`null` se non è stato scritto nulla), `prompt_tokens`, `completion_tokens`, `usage_partial` e `attempts` |
| `evicted_requests` | quante richieste sono uscite da `requests` per far posto alle nuove |
| `clients` | una riga per client, in ordine di nome: `name`, `requests`, `outcomes` (richieste per esito), `prompt_tokens`, `completion_tokens`. `_default` raccoglie le richieste con la chiave del gateway o senza chiave (compresi i rifiuti per chiave errata); oltre 50 nomi le altre finiscono in `_other`. La dashboard le mostra nella sezione "Applicazioni" |
| `targets[].cooldown_active` | `true` se il target è in cooldown adesso, secondo il router |
| `targets[].cooldown_until` | fine del cooldown in corso (assente se non c'è); la riga aggregata `_other` non lo mostra. `last_cooldown_until` è l'ultimo cooldown registrato, anche se già scaduto: la scadenza in vigore è quella di `cooldown_until` e `cooldown_active`, che vengono dal router |

I tentativi, in `requests[].attempts`, `recent` e `rate_limits`, hanno in più `seq` (da 1 dentro
la richiesta), `upstream_id` (l'`X-Request-Id` del provider, al massimo 128 byte), `prompt_known`, `completion_known`,
`usage` e, se non sono riusciti, `class`: `rate_limited`, `http_4xx`, `http_5xx`, `redirect`,
`timeout_header`, `timeout_first_data`, `timeout_idle`, `network`, `missing_key`,
`stream_interrupted`, `stream_error` o `canceled`. Nei tentativi di una richiesta
`provider/modello` il campo `alias` è assente. Un tentativo che fallisce dopo gli header (timeout
del primo dato, nessun dato prima del limite o della fine, connessione persa) ora riporta in
`status` lo stato ricevuto (per esempio 200), con il guasto in `error` e `class`.

## Possibili estensioni

- Snapshot JSON periodico dei contatori, con scritture rare per non consumare la SD (oggi i
  contatori si azzerano al riavvio).
- Wrapper Python che avvia `gollmd` come sottoprocesso.
