# Baseline delle misure

Misure del 2026-12-22 prima (`7a5958c`, commit di partenza della fase) e dopo (`9143fdc`) le
modifiche di stabilità, con gli strumenti di `9143fdc` per entrambe le revisioni. Servono da
riferimento per le fasi successive: le soglie sono negli [obiettivi](../obiettivi.md).

## Ambiente

| | |
|---|---|
| Macchina | Apple M4 Pro, 12 core, 24 GiB |
| Sistema operativo | macOS 26.7.3, darwin/arm64 |
| Go | 1.27.5 |
| Binario | `make build` (CGO spento, `-trimpath`, simboli rimossi) |
| Runtime | `GOGC`, `GOMEMLIMIT` e `GOMAXPROCS` non impostati (default) |

Gateway, finto upstream e client girano sulla stessa macchina, via loopback. Le prove sono
sequenziali.

## Come si ripete

```sh
go build -o dist/memtest ./tools/memtest
go build -o dist/loadtest ./tools/loadtest
# 5 volte ciascuno; -prompt 4096 o 204800, -streams 1, 10 o 50, -mode sse o json
./dist/memtest -bin ./dist/gollmd -streams 50 -prompt 204800
# 5 volte ciascuno; -mode sse o json, -clients 1, 10 o 50
./dist/loadtest -bin ./dist/gollmd -label <commit> -chunk-delay 1ms -mode sse -clients 10 -requests 5000
# -requests 1000 con 1 client, 2000 con -scenario fail429, timeout e interrupt (10 client)
./dist/loadtest -bin ./dist/gollmd -label <commit> -chunk-delay 1ms -scenario fail429 -requests 2000
./dist/loadtest -bin ./dist/gollmd -label <commit> -chunk-delay 1ms -requests 5000 -poll-stats 1s
./dist/loadtest -bin ./dist/gollmd -label <commit> -chunk-delay 1ms -clients 10 -duration 30m
go test -run '^$' -bench . -benchmem -count 5 ./internal/proxy ./internal/metrics
```

Per `7a5958c` si compila in una worktree (`git worktree add <dir> 7a5958c`) e, per i benchmark,
vi si copiano i due `bench_test.go`.

## Risultati

Ogni cella è la mediana di 5 esecuzioni, fra parentesi minimo e massimo. «Completate / avviate»
somma le 5 esecuzioni; in `loadtest` conta anche le richieste dirette e il riscaldamento. La RSS è
in MB (1 MB = 1024 KB): il picco per `memtest`, il valore a fine prova per `loadtest`, che non
misura il picco. I p95 (ms) sono quelli del percorso tramite gateway; l'ultima colonna numerica è
il ritardo aggiunto, p95 delle differenze a coppie con l'accesso diretto (`added_first_byte_p95_ms`
/ `added_total_p95_ms`, ms).

| Commit | Scenario | Completate / avviate | RSS | B/op | p95 primo byte | p95 totale | Richieste/s | Ritardo aggiunto p95 (primo byte / totale) | Note |
|---|---|---|---|---|---|---|---|---|---|
| `7a5958c` | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,2 (25,9–26,5) | — | — | — | — | — | a riposo 12,5, dopo 26,2 |
| `9143fdc` | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,6 (26,1–26,8) | — | — | — | — | — | a riposo 12,5, dopo 26,6 |
| `7a5958c` | memtest: SSE, 1 stream, 200 KiB | 5 / 5 | picco 14,8 (14,6–14,9) | — | — | — | — | — | a riposo 12,6, dopo 14,8 |
| `9143fdc` | memtest: SSE, 1 stream, 200 KiB | 5 / 5 | picco 14,6 (14,4–14,8) | — | — | — | — | — | a riposo 12,3, dopo 14,7 |
| `7a5958c` | memtest: SSE, 10 stream, 200 KiB | 50 / 50 | picco 25,5 (24,9–25,7) | — | — | — | — | — | a riposo 12,5, dopo 25,5 |
| `9143fdc` | memtest: SSE, 10 stream, 200 KiB | 50 / 50 | picco 24,6 (24,2–25,0) | — | — | — | — | — | a riposo 12,5, dopo 24,6 |
| `7a5958c` | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 56,9 (54,7–58,7) | — | — | — | — | — | a riposo 12,7, dopo 57,1 |
| `9143fdc` | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 54,2 (53,5–57,8) | — | — | — | — | — | a riposo 12,4, dopo 54,3 |
| `7a5958c` | memtest: JSON, 50 richieste, 4 KiB | 250 / 250 | picco 22,6 (18,9–23,3) | — | — | — | — | — | a riposo 12,4, dopo 22,9 |
| `9143fdc` | memtest: JSON, 50 richieste, 4 KiB | 250 / 250 | picco 22,3 (18,7–23,5) | — | — | — | — | — | a riposo 12,4, dopo 22,7 |
| `7a5958c` | memtest: JSON, 50 richieste, 200 KiB | 250 / 250 | picco 52,1 (51,8–52,8) | — | — | — | — | — | a riposo 12,6, dopo 53,1 |
| `9143fdc` | memtest: JSON, 50 richieste, 200 KiB | 250 / 250 | picco 52,0 (51,1–52,3) | — | — | — | — | — | a riposo 12,4, dopo 52,4 |
| `7a5958c` | loadtest: ok SSE, 1 client | 10200 / 10200 | fine 20,2 (19,8–20,6) | — | 1,7 (1,7–1,7) | 27,8 (27,8–27,8) | 18 (18–18) | 1,10 (1,09–1,12) / 0,60 (0,58–0,67) | RSS all'inizio 12,6; CPU 5,6 s |
| `9143fdc` | loadtest: ok SSE, 1 client | 10200 / 10200 | fine 20,1 (19,4–20,7) | — | 1,7 (1,7–1,7) | 27,9 (27,8–27,9) | 18 (18–18) | 1,10 (1,09–1,14) / 0,67 (0,59–0,82) | RSS all'inizio 12,4; CPU 5,5 s |
| `7a5958c` | loadtest: ok SSE, 10 client | 52000 / 52000 | fine 22,7 (22,5–22,8) | — | 1,8 (1,5–1,9) | 24,0 (23,3–24,3) | 214 (214–216) | 1,23 (1,01–1,34) / 1,51 (0,02–1,86) | RSS all'inizio 12,5; CPU 6,0 s |
| `9143fdc` | loadtest: ok SSE, 10 client | 52000 / 52000 | fine 22,7 (22,4–23,0) | — | 1,7 (1,6–1,8) | 24,1 (23,5–24,4) | 214 (214–215) | 1,16 (1,15–1,23) / 1,41 (0,01–1,61) | RSS all'inizio 12,5; CPU 5,9 s |
| `7a5958c` | loadtest: ok SSE, 50 client | 60000 / 60000 | fine 26,7 (26,2–27,1) | — | 11,8 (11,4–12,1) | 34,0 (33,9–34,0) | 896 (886–898) | 7,56 (7,46–8,02) / 8,88 (8,63–8,94) | RSS all'inizio 12,5; CPU 6,4 s |
| `9143fdc` | loadtest: ok SSE, 50 client | 60000 / 60000 | fine 26,5 (26,5–27,0) | — | 11,7 (11,3–12,0) | 34,1 (33,6–34,7) | 898 (893–911) | 7,62 (7,17–7,68) / 8,97 (8,71–9,59) | RSS all'inizio 12,4; CPU 6,4 s |
| `7a5958c` | loadtest: ok JSON, 1 client | 10200 / 10200 | fine 20,2 (19,4–20,5) | — | 23,9 (23,9–24,0) | 23,9 (23,9–24,0) | 22 (22–22) | 2,40 (2,35–2,41) / 2,40 (2,35–2,42) | RSS all'inizio 12,6; CPU 1,3 s |
| `9143fdc` | loadtest: ok JSON, 1 client | 10200 / 10200 | fine 19,7 (18,3–20,2) | — | 23,9 (23,9–24,0) | 23,9 (23,9–24,1) | 22 (22–22) | 2,36 (2,35–2,40) / 2,38 (2,35–2,41) | RSS all'inizio 12,5; CPU 1,3 s |
| `7a5958c` | loadtest: ok JSON, 10 client | 52000 / 52000 | fine 22,9 (22,8–23,6) | — | 27,1 (27,1–27,2) | 27,1 (27,1–27,2) | 211 (211–212) | 5,12 (4,99–5,22) / 5,13 (5,00–5,23) | RSS all'inizio 12,6; CPU 4,0 s |
| `9143fdc` | loadtest: ok JSON, 10 client | 52000 / 52000 | fine 23,0 (22,8–23,2) | — | 27,2 (27,1–27,4) | 27,2 (27,1–27,5) | 211 (210–212) | 5,16 (4,98–5,37) / 5,16 (4,98–5,37) | RSS all'inizio 12,4; CPU 4,0 s |
| `7a5958c` | loadtest: ok JSON, 50 client | 60000 / 60000 | fine 26,5 (26,2–26,6) | — | 26,9 (26,8–27,8) | 26,9 (26,8–27,8) | 1079 (1072–1082) | 4,96 (4,71–5,70) / 4,96 (4,71–5,70) | RSS all'inizio 12,5; CPU 2,2 s |
| `9143fdc` | loadtest: ok JSON, 50 client | 60000 / 60000 | fine 26,2 (26,0–26,8) | — | 27,1 (26,8–28,5) | 27,1 (26,8–28,5) | 1078 (1075–1082) | 5,06 (4,79–6,38) / 5,06 (4,79–6,38) | RSS all'inizio 12,4; CPU 2,2 s |
| `7a5958c` | loadtest: fail429 SSE, 10 client | 22000 / 22000 | fine 22,3 (22,1–23,2) | — | 2,6 (2,1–3,2) | 24,7 (24,4–24,9) | 215 (213–216) | 2,00 (1,72–2,32) / 1,79 (1,42–1,88) | RSS all'inizio 12,8; CPU 2,7 s |
| `9143fdc` | loadtest: fail429 SSE, 10 client | 22000 / 22000 | fine 22,4 (22,1–23,0) | — | 2,6 (2,4–2,9) | 24,8 (24,6–24,8) | 214 (213–215) | 2,06 (1,79–2,28) / 1,69 (0,94–2,27) | RSS all'inizio 12,6; CPU 2,8 s |
| `7a5958c` | loadtest: timeout SSE, 10 client | 22000 / 22000 | fine 23,1 (22,8–23,4) | — | 214,3 (214,2–214,4) | 235,3 (235,1–235,9) | 39 (39–39) | 213,11 (213,06–213,27) / 210,46 (210,38–210,96) | RSS all'inizio 12,7; CPU 6,2 s |
| `9143fdc` | loadtest: timeout SSE, 10 client | 22000 / 22000 | fine 22,9 (22,7–23,0) | — | 214,4 (214,3–214,6) | 235,5 (235,2–235,7) | 39 (39–39) | 213,29 (212,90–213,41) / 210,49 (210,37–210,78) | RSS all'inizio 12,6; CPU 6,2 s |
| `7a5958c` | loadtest: interrupt SSE, 10 client | 19800 / 22000 | fine 22,6 (22,3–23,0) | — | 1,4 (1,3–1,5) | 24,0 (23,9–24,1) | 206 (206–207) | 0,89 (0,86–0,98) / 1,29 (1,18–1,39) | RSS all'inizio 12,6; CPU 2,4 s; 2200 interruzioni volute |
| `9143fdc` | loadtest: interrupt SSE, 10 client | 19800 / 22000 | fine 22,6 (22,1–23,1) | — | 1,4 (1,4–1,5) | 24,1 (23,8–24,2) | 206 (206–207) | 0,98 (0,81–1,02) / 1,34 (1,29–1,36) | RSS all'inizio 12,5; CPU 2,4 s; 2200 interruzioni volute |
| `7a5958c` | loadtest: ok SSE, 10 client, `-poll-stats 1s` | 52000 / 52000 | fine 23,0 (22,8–23,5) | — | 1,7 (1,6–1,8) | 24,0 (23,4–24,1) | 215 (214–215) | 1,10 (1,03–1,23) / 1,18 (0,11–1,49) | RSS all'inizio 12,5; CPU 5,9 s |
| `9143fdc` | loadtest: ok SSE, 10 client, `-poll-stats 1s` | 52000 / 52000 | fine 23,0 (22,4–24,0) | — | 1,8 (1,3–1,9) | 23,9 (23,3–24,3) | 215 (214–216) | 1,23 (0,80–1,29) / 1,02 (-0,00–1,65) | RSS all'inizio 12,5; CPU 6,1 s |
| `9143fdc` | loadtest: stabilità 30 min, ok SSE, 10 client | 387946 / 387946 | fine 24,9 | — | 1,7 | 23,9 | 215 | 1,14 / 1,22 | 30 cicli; RSS a fine riposo 23,4–24,9 (primo 23,4, ultimo 24,9); CPU 224 s; una sola esecuzione |
| `7a5958c` | `BenchmarkParseRequest/4KiB` | — | — | 16592 (16592–16593) | — | — | — | — | 4579 (4530–4670) ns/op; 20 allocs/op |
| `7a5958c` | `BenchmarkParseRequest/200KiB` | — | — | 680224 (680200–680239) | — | — | — | — | 163202 (162505–172038) ns/op; 31 allocs/op |
| `7a5958c` | `BenchmarkBuildBody/4KiB` | — | — | 5511 (5511–5511) | — | — | — | — | 2274 (2267–2287) ns/op; 15 allocs/op |
| `7a5958c` | `BenchmarkBuildBody/200KiB` | — | — | 214071 (214045–214084) | — | — | — | — | 71762 (71570–72092) ns/op; 15 allocs/op |
| `7a5958c` | `BenchmarkTailUsage` | — | — | 153458 (153457–153458) | — | — | — | — | 13394 (13361–13447) ns/op; 22 allocs/op |
| `7a5958c` | `BenchmarkRecordParallel` | — | — | 0 (0–0) | — | — | — | — | 166 (165–168) ns/op; 0 allocs/op |
| `9143fdc` | `BenchmarkParseRequest/4KiB` | — | — | 16593 (16592–16594) | — | — | — | — | 4507 (4501–4564) ns/op; 20 allocs/op |
| `9143fdc` | `BenchmarkParseRequest/200KiB` | — | — | 680205 (680198–680252) | — | — | — | — | 163234 (162461–163713) ns/op; 31 allocs/op |
| `9143fdc` | `BenchmarkBuildBody/4KiB` | — | — | 5511 (5511–5511) | — | — | — | — | 2296 (2273–2319) ns/op; 15 allocs/op |
| `9143fdc` | `BenchmarkBuildBody/200KiB` | — | — | 214117 (214103–214170) | — | — | — | — | 72123 (71284–74475) ns/op; 15 allocs/op |
| `9143fdc` | `BenchmarkTailUsage` | — | — | 153458 (153458–153458) | — | — | — | — | 13318 (13245–13431) ns/op; 22 allocs/op |
| `9143fdc` | `BenchmarkRecordParallel` | — | — | 0 (0–0) | — | — | — | — | 166 (165–168) ns/op; 0 allocs/op |
| `fa924b0` (fase 2) | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,7 (25,9–27,0) | — | — | — | — | — | a riposo 12,4, dopo 26,7 |
| `fa924b0` (fase 2) | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 58,3 (56,8–59,7) | — | — | — | — | — | a riposo 12,4, dopo 58,5 |
| `174f306` | memtest: SSE, 50 stream, 200 KiB, confronto alternato | 500 / 500 | picco 57,7 (53,4–60,7) | — | — | — | — | — | 10 esecuzioni, alternate a `fa924b0` |
| `fa924b0` (fase 2) | memtest: SSE, 50 stream, 200 KiB, confronto alternato | 500 / 500 | picco 57,1 (53,6–59,2) | — | — | — | — | — | 10 esecuzioni, alternate a `174f306` |
| `fa924b0` (fase 2) | loadtest: ok SSE, 10 client, `-poll-stats 1s` | 31200 / 31200 | fine 22,9 (22,4–23,9) | — | 1,6 (1,5–1,7) | 23,0 (22,9–23,3) | 222 (222–225) | 1,13 (0,98–1,23) / 0,91 (0,31–1,01) | RSS all'inizio 12,4; CPU 6,0 s; 3 esecuzioni |
| `fa924b0` (fase 2) | loadtest: ok SSE, 10 client, `--access-log` | 31200 / 31200 | fine 23,2 (23,0–23,4) | — | 1,5 (1,3–1,6) | 23,1 (22,6–23,2) | 221 (221–223) | 1,10 (0,86–1,11) / 0,53 (0,45–0,84) | RSS all'inizio 12,4; CPU 5,9 s; stderr su file; 3 esecuzioni |
| Raspberry Pi 3 (da compilare a mano) | | | | | | | | | |
| `1386d03` (inizio fase 3) | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,6 (26,6–27,0) | — | — | — | — | — | a riposo 12,4, dopo 26,7 |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,8 (26,4–27,1) | — | — | — | — | — | a riposo 12,5, dopo 26,9 |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 4 KiB, `GOMEMLIMIT=48MiB` | 250 / 250 | picco 27,2 (26,9–27,8) | — | — | — | — | — | a riposo 12,5, dopo 27,2 |
| `1386d03` (inizio fase 3) | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 58,5 (56,3–59,6) | — | — | — | — | — | a riposo 12,4, dopo 58,7 |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 55,1 (52,4–56,0) | — | — | — | — | — | a riposo 12,3, dopo 55,2; **sopra i 50 MiB del criterio di uscita** |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 200 KiB, `GOMEMLIMIT=48MiB` | 250 / 250 | picco 51,9 (51,4–52,4) | — | — | — | — | — | a riposo 12,4, dopo 51,9 |
| `2cbd633` (prima della correzione finale) | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,7 (25,2–27,1) | — | — | — | — | — | stessa sessione della riga `b69b028` |
| `b69b028` (correzione finale) | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 26,2 (25,4–26,3) | — | — | — | — | — | a riposo 12,3 |
| `2cbd633` (prima della correzione finale) | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 53,8 (52,3–54,4) | — | — | — | — | — | stessa sessione della riga `b69b028` |
| `b69b028` (correzione finale) | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 54,1 (53,3–54,7) | — | — | — | — | — | a riposo 12,3, dopo 54,1; **sopra i 50 MiB del criterio di uscita** |
| `2cbd633` (prima della correzione finale) | memtest: SSE, 50 stream, 200 KiB, `GOMEMLIMIT=48MiB` | 150 / 150 | picco 51,8 (51,3–52,5) | — | — | — | — | — | 3 esecuzioni |
| `b69b028` (correzione finale) | memtest: SSE, 50 stream, 200 KiB, `GOMEMLIMIT=48MiB` | 150 / 150 | picco 52,1 (50,6–52,4) | — | — | — | — | — | 3 esecuzioni |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 200 KiB, `GOGC=50` | 250 / 250 | picco 50,0 (49,5–51,6) | — | — | — | — | — | a riposo 12,5, dopo 50,0 |
| `e9b4293` (fine fase 3) | memtest: SSE, 50 stream, 200 KiB, `GOGC=20` | 250 / 250 | picco 47,1 (46,3–47,2) | — | — | — | — | — | a riposo 13,1, dopo 47,2 |
| `e9b4293` (fine fase 3) | pressione: SSE, 50 stream, 1 MiB, nessun limite | 150 / 150 | picco 162,7 (158,6–165,8) | — | — | — | — | — | 3 esecuzioni; 50 accettate per esecuzione; a riposo 12,3, dopo 1 s 162,9, dopo 30 s 162,9; `max_body_bytes: 4194304` |
| `e9b4293` (fine fase 3) | pressione: SSE, 50 stream, 1 MiB, `max_concurrent: 10` | 30 / 30 accettate, 120 rifiutate | picco 53,6 (52,0–55,3) | — | — | — | — | — | 3 esecuzioni; 10 accettate e 40 rifiutate (503 `gateway_busy`) per esecuzione; a riposo 12,3, dopo 1 s 53,7, dopo 30 s 53,7; upstream al massimo 10 |
| `1386d03` (inizio fase 3) | loadtest: ok SSE, 10 client | 52000 / 52000 | fine 23,0 (21,0–23,4) | — | 1,7 (1,6–1,8) | 23,5 (23,3–23,7) | 222 (221–222) | 1,27 (1,21–1,43) / 1,48 (1,17–1,56) | RSS all'inizio 12,4; CPU 6,3 s |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 10 client | 31200 / 31200 | fine 23,2 (23,0–23,4) | — | 1,7 (1,6–1,8) | 23,5 (23,2–23,5) | 222 (221–222) | 1,24 (1,10–1,30) / 0,87 (0,77–1,45) | RSS all'inizio 12,3; CPU 6,4 s; 3 esecuzioni |
| `1386d03` (inizio fase 3) | loadtest: ok SSE, 50 client | 60000 / 60000 | fine 27,0 (26,7–27,8) | — | 12,8 (12,6–13,6) | 35,8 (35,4–36,7) | 880 (862–886) | 8,54 (8,07–9,16) / 10,22 (9,54–10,75) | RSS all'inizio 12,5; CPU 7,0 s |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 50 client | 36000 / 36000 | fine 26,8 (26,5–27,2) | — | 12,0 (10,8–12,0) | 34,3 (33,2–34,8) | 903 (898–925) | 7,77 (7,08–7,84) / 9,32 (8,41–9,48) | RSS all'inizio 12,5; CPU 6,3 s; 3 esecuzioni |
| `1386d03` (inizio fase 3) | loadtest: ok JSON, 10 client | 52000 / 52000 | fine 23,1 (22,7–23,3) | — | 27,6 (27,2–28,2) | 27,6 (27,2–28,2) | 215 (213–216) | 5,73 (5,30–6,33) / 5,75 (5,31–6,33) | RSS all'inizio 12,4; CPU 4,1 s |
| `e9b4293` (fine fase 3) | loadtest: ok JSON, 10 client | 31200 / 31200 | fine 22,9 (22,2–23,0) | — | 26,9 (26,5–27,0) | 26,9 (26,5–27,0) | 217 (217–218) | 5,18 (4,72–5,26) / 5,19 (4,73–5,26) | RSS all'inizio 12,4; CPU 4,0 s; 3 esecuzioni |
| `1386d03` (inizio fase 3) | loadtest: ok JSON, 50 client | 60000 / 60000 | fine 27,0 (26,5–28,2) | — | 25,0 (23,2–25,4) | 25,0 (23,2–25,4) | 1147 (1137–1158) | 3,73 (2,28–3,94) / 3,73 (2,28–3,94) | RSS all'inizio 12,4; CPU 2,2 s |
| `e9b4293` (fine fase 3) | loadtest: ok JSON, 50 client | 36000 / 36000 | fine 26,5 (26,4–26,8) | — | 24,9 (24,5–25,0) | 24,9 (24,5–25,0) | 1137 (1136–1143) | 3,52 (3,27–3,86) / 3,52 (3,28–3,86) | RSS all'inizio 12,3; CPU 2,2 s; 3 esecuzioni |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 50 client, 200 KiB | 18000 / 18000 | fine 68,0 (66,4–71,3) | — | 25,5 (25,5–26,9) | 46,8 (45,9–47,0) | 659 (640–661) | 14,87 (14,38–14,90) / 14,89 (14,34–15,45) | CPU 5,2 (5,2–5,3) s, di cui utente 1,6 s; 3 esecuzioni |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 50 client, 200 KiB, `GOMEMLIMIT=48MiB` | 18000 / 18000 | fine 55,0 (53,0–55,0) | — | 25,6 (25,3–26,7) | 45,9 (45,6–47,1) | 658 (657–666) | 14,67 (14,55–15,35) / 14,46 (14,43–15,17) | CPU 5,2 (5,2–5,2) s, di cui utente 1,5 s; 3 esecuzioni |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 50 client, 200 KiB, `GOGC=50` | 18000 / 18000 | fine 55,7 (52,4–56,3) | — | 27,5 (26,9–28,1) | 50,6 (47,4–51,3) | 648 (641–660) | 16,84 (15,57–17,34) / 17,52 (15,67–19,58) | CPU 5,9 (5,9–6,0) s, di cui utente 2,0 s; 3 esecuzioni |
| `e9b4293` (fine fase 3) | loadtest: ok SSE, 50 client, 200 KiB, `GOGC=20` | 18000 / 18000 | fine 48,4 (47,9–50,1) | — | 28,3 (26,8–29,1) | 50,9 (50,5–52,5) | 652 (640–652) | 16,23 (15,50–17,96) / 20,42 (19,50–20,66) | CPU 7,9 (7,8–8,0) s, di cui utente 3,4 s; 3 esecuzioni |
| `1386d03` (inizio fase 3) | `BenchmarkChat/4KiB-1attempt` | — | — | 58154 (58036–58424) | — | — | — | — | 128609 (126822–129230) ns/op; 167 allocs/op |
| `e9b4293` (fine fase 3) | `BenchmarkChat/4KiB-1attempt` | — | — | 51281 (51204–51438) | — | — | — | — | 128301 (127568–129194) ns/op; 161 allocs/op |
| `1386d03` (inizio fase 3) | `BenchmarkChat/4KiB-2attempts` | — | — | 75383 (74672–76506) | — | — | — | — | 246325 (244752–250677) ns/op; 288 allocs/op |
| `e9b4293` (fine fase 3) | `BenchmarkChat/4KiB-2attempts` | — | — | 61877 (60972–62201) | — | — | — | — | 241946 (239469–242478) ns/op; 268 allocs/op |
| `1386d03` (inizio fase 3) | `BenchmarkChat/200KiB-1attempt` | — | — | 1130187 (1125530–1138519) | — | — | — | — | 868645 (697482–880440) ns/op; 205 allocs/op |
| `e9b4293` (fine fase 3) | `BenchmarkChat/200KiB-1attempt` | — | — | 839005 (835818–855365) | — | — | — | — | 814717 (641630–831401) ns/op; 181 allocs/op |
| `1386d03` (inizio fase 3) | `BenchmarkChat/200KiB-2attempts` | — | — | 1497370 (1482398–1507798) | — | — | — | — | 1262498 (1162875–1405446) ns/op; 338 allocs/op |
| `e9b4293` (fine fase 3) | `BenchmarkChat/200KiB-2attempts` | — | — | 915463 (908754–925084) | — | — | — | — | 1017240 (994158–1116019) ns/op; 294 allocs/op |
| `0612546` (fine fase 3), Raspberry Pi 3, aarch64 | memtest: SSE, 50 stream, 4 KiB | 250 / 250 | picco 18,3 (18,1–18,8) | — | — | — | — | — | a riposo 7,0–7,2, dopo 18,3 |
| `0612546` (fine fase 3), Raspberry Pi 3, aarch64 | memtest: SSE, 50 stream, 200 KiB | 250 / 250 | picco 42,9 (25,4–44,2) | — | — | — | — | — | a riposo 7,0–7,2, dopo 15,4–44,2 |
| `0612546` (fine fase 3), Raspberry Pi 3, aarch64 | memtest: SSE, 50 stream, 200 KiB, `GOMEMLIMIT=48MiB` | 250 / 250 | picco 33,2 (30,1–44,9) | — | — | — | — | — | a riposo 7,0–7,2, dopo 17,3–41,2 |
| `0612546` (fine fase 3), Raspberry Pi 3, aarch64 | memtest: pressione, 50 prompt da 1 MiB, `max_concurrent: 10` | 10 / 10 accettate, 40 rifiutate | picco 41,9 | — | — | — | — | — | 1 esecuzione; dopo 30 s 42,0 |
| `ce61558` (fine fase 3, v0.3.0) | memtest: SSE, 50 stream, 4 KiB | 150 / 150 | picco 26,1 (25,9–26,2) | — | — | — | — | — | a riposo 12,4, dopo 26,2; 3 esecuzioni |
| `182dca9` (fase 4) | memtest: SSE, 50 stream, 4 KiB | 150 / 150 | picco 26,7 (25,5–26,7) | — | — | — | — | — | a riposo 12,6, dopo 26,8; 3 esecuzioni |
| `ce61558` (fine fase 3, v0.3.0) | memtest: SSE, 50 stream, 200 KiB | 650 / 650 | picco 53,8 (51,3–55,1) | — | — | — | — | — | 13 esecuzioni |
| `182dca9` (fase 4) | memtest: SSE, 50 stream, 200 KiB | 650 / 650 | picco 53,8 (52,4–55,0) | — | — | — | — | — | 13 esecuzioni |
| `ce61558` (fine fase 3, v0.3.0) | loadtest: ok SSE, 10 client, `-poll-stats 1s` | 31200 / 31200 | fine 23,4 (23,2–23,8) | — | 1,32 (1,17–1,35) | 22,66 (22,58–22,72) | 223,1 (223,1–223,3) | 0,85 (0,76–0,85) / 0,53 (0,34–0,60) | RSS all'inizio 12,4; CPU 5,8 s; 3 esecuzioni |
| `182dca9` (fase 4) | loadtest: ok SSE, 10 client, `-poll-stats 1s` | 31200 / 31200 | fine 23,0 (22,9–23,2) | — | 1,30 (1,27–1,39) | 22,64 (22,51–23,07) | 223,2 (223,0–223,9) | 0,88 (0,84–0,97) / 0,45 (0,42–1,01) | RSS all'inizio 12,4; CPU 6,0 s; 3 esecuzioni |

## Pause del GC

Una sola esecuzione per revisione (SSE, 50 stream, prompt da 200 KiB). `GODEBUG=gctrace=1` è
impostato sul solo gateway, passando a `memtest` come `-bin` uno script:

```sh
printf '#!/bin/sh\nGODEBUG=gctrace=1 exec ./dist/gollmd "$@"\n' >dist/gollmd-gc && chmod +x dist/gollmd-gc
./dist/memtest -bin ./dist/gollmd-gc -stderr -prompt 204800
```

La pausa è la somma delle due fasi stop-the-world di ogni ciclo (tempo di orologio).

| Commit | Cicli | Pausa mediana (ms) | Pausa massima (ms) | Pause totali (ms) | Heap massimo a fine ciclo (MB) | Heap vivo massimo (MB) | RSS di picco (MB) |
|---|---|---|---|---|---|---|---|
| `7a5958c` | 6 | 0,110 | 0,286 | 0,73 | 33 | 23 | 58,0 |
| `9143fdc` | 7 | 0,088 | 0,169 | 0,63 | 41 | 21 | 58,5 |

## Confronto

- Nessuna risposta incompleta, a parte le interruzioni volute dello scenario `interrupt`.
- Le modifiche di stabilità non spostano in modo misurabile memoria, latenze, richieste/s o
  allocazioni: le differenze stanno negli intervalli fra esecuzioni, e i picchi mediani di
  `memtest` a 50 stream cambiano di +1,5% (4 KiB) e −4,7% (200 KiB), entro il ±5% richiesto.
- Rispetto ai budget della sezione 2 degli obiettivi, su questa macchina: RSS a riposo circa
  12,5 MB (≤ 15), binario 7,4 MiB (≤ 8), picco con 4 KiB 26,6 MB (≤ 30), ritardo p95 aggiunto al primo byte con 4 KiB e
  10 client 1,16 ms in SSE e 5,16 ms in JSON (≤ 5 ms: in JSON è appena sopra, come prima delle
  modifiche, con 5,12 ms). Il picco con 200 KiB, 54,2 MB, resta sopra i 50 MB: è lavoro della
  fase 3.
- Nella prova di 30 minuti la RSS a fine riposo sale da 23,4 a 24,9 MB, sempre più lentamente
  (le ultime tre letture sono uguali), e non scende durante i 30 s di riposo. La prova è stata
  fatta solo su `9143fdc`.

## Fase 2

Misure del 2026-12-22 su `fa924b0` (tracciamento delle richieste), stessa macchina e stessi
parametri di «Come si ripete». Le righe di `memtest` sono mediane di 5 esecuzioni, quelle di
`loadtest` di 3. `memtest` e `loadtest` sono quelli di `fa924b0`, che dopo `9143fdc` controllano
in modo più severo che le risposte siano complete. Con `--access-log` si aggiunge
`-gateway-args --access-log -stderr`, con lo stderr del gateway rediretto su un file: 5200 righe
`msg=request` per esecuzione, una per richiesta passata dal gateway.

- Nessuna risposta incompleta.
- Richieste/s: 222 con `-poll-stats 1s` contro 215 di `9143fdc` (+3%), 221 con `--access-log`
  contro 214 della riga senza poll (+3%). Il budget era entro il 5%: non si vede alcun costo, e
  lo scarto in più è variazione fra sessioni di misura. Il file su disco locale non dice quanto
  costerebbe un lettore di stderr lento.
- Picco con 4 KiB: 26,7 MB contro 26,6 (+0,1), entro i +2 MiB.
- Picco con 200 KiB: 58,3 MB contro 54,2 della riga di fase 1, **oltre il budget di +2 MiB**
  (+4,1). Nel confronto alternato, fatto subito dopo, la base della fase 2 (`174f306`, il codice
  della fase 1) arriva a 57,7 MB e `fa924b0` a 57,1: lo scarto dalla riga vecchia non dipende dal
  codice della fase 2. Resta sopra i 50 MB degli obiettivi (lavoro della fase 3).
- Il binario passa a 7,45 MiB (7812290 byte), entro gli 8.

## Fase 3

Misure del 2026-12-22, stessa macchina e stessi parametri di «Come si ripete». L'inizio è
`1386d03` (codice di fase 2 più il benchmark `BenchmarkChat`), la fine `e9b4293`, entrambi con
`memtest` e `loadtest` di questa fase. `memtest` e benchmark: mediana di 5 esecuzioni; `loadtest`:
5 all'inizio, 3 alla fine; prova di pressione: 3. Le impostazioni del runtime (`GOMEMLIMIT`,
`GOGC`) sono date al solo gateway tramite uno script passato come `-bin`, come per le pause del GC.
Il tracciamento delle richieste (fase 2) è sempre attivo. La prova di pressione:

```sh
./dist/memtest -bin ./dist/gollmd -streams 50 -prompt 1048576 -recover 30s \
  -extra-yaml 'server: {max_body_bytes: 4194304}'                     # poi con max_concurrent: 10
# costo in CPU delle impostazioni del runtime, 3 volte ciascuna
./dist/loadtest -bin ./dist/gollmd -chunk-delay 1ms -mode sse -clients 50 -prompt 204800 -requests 2000
```

- Nessuna risposta accettata incompleta. Con `max_concurrent: 10` le 40 richieste oltre il limite
  ricevono 503 `gateway_busy` e l'upstream non vede mai più di 10 richieste.
- Byte allocati per richiesta (`BenchmarkChat`): −38,9% con 200 KiB e due tentativi (obiettivo
  −20%), −25,8% con un tentativo, −17,9% e −11,8% con 4 KiB. `ParseRequest` e `BuildBody` non
  cambiano (+0,1%; due o tre allocazioni in più in `ParseRequest`, introdotte dalle modifiche di questa fase).
- Richieste/s entro il 5%: SSE 10 client 222 → 222, SSE 50 client 880 → 903 (+2,6%), JSON 10
  client 215 → 217 (+1,1%), JSON 50 client 1147 → 1137 (−0,9%). Il ritardo aggiunto non peggiora.
- Picco con 4 KiB: 26,6 → 26,8 MB, entro i +2 MiB.
- **Criterio di uscita non raggiunto.** Il picco con 200 KiB senza `GOMEMLIMIT` scende da 58,5 a
  55,1 MB (−3,4), sopra i 50 MiB (i MB di queste misure sono MiB). La soglia resta 50 MiB. Il
  compromesso: la riduzione delle copie toglie quasi il 40% delle allocazioni per richiesta, ma il
  picco di RSS dipende anche da quando il GC restituisce memoria, e il GC con `GOGC=100` lascia
  crescere l'heap fino al doppio di quello vivo. Le alternative misurate:
  - `GOMEMLIMIT=48MiB` (il valore di `deploy/gollmd.service`): 51,9 MB, senza costo di CPU
    misurabile (5,2 s in entrambi i casi nel `loadtest` con 200 KiB). Non è un tetto alla RSS.
  - `GOGC=50`: 50,0 MB (49,5–51,6), al limite, con il 14% di CPU in più (5,9 s contro 5,2;
    utente +30%).
  - `GOGC=20`: 47,1 MB, con il 53% di CPU in più (7,9 s; utente più che doppia) e 13,1 MB a riposo.
  - `max_concurrent`: limita il picco in proporzione alle richieste ammesse, al prezzo di
    rifiutare le altre.

  La spec scarta l'impostazione di `GOMEMLIMIT` o `GOGC` dentro il binario (nasconderebbe il costo
  in CPU e deciderebbe al posto di chi installa), e la riscrittura del solo campo `model` non è
  stata tentata perché l'obiettivo sui byte allocati era già raggiunto. Il README documenta le
  opzioni del runtime per il Pi; la verifica vera resta la misura sul Pi.
- Prova di pressione (50 prompt da 1 MiB): senza limite la RSS arriva a 162,7 MB, con
  `max_concurrent: 10` a 53,6 MB. In nessuno dei due casi la RSS scende entro 30 s dalla fine
  della prova: il runtime Go restituisce la memoria al sistema a poco a poco, e su Linux il
  ritmo può essere diverso. Il `loadtest` con 200 KiB e 50 client finisce a 68,0 MB, sopra il picco di
  `memtest`, perché ripete le richieste per più tempo.
- Misura sul Raspberry Pi 3 (aarch64, binari compilati da `0612546`), 5 esecuzioni intercalate:
  - 4 KiB: picco 18,3 MB; 200 KiB: 42,9 MB (25,4–44,2); 200 KiB con `GOMEMLIMIT=48MiB`:
    33,2 MB (30,1–44,9). A riposo 7,0–7,2 MB, contro 12,4 su macOS.
  - **Sul Pi il criterio di uscita è rispettato**: 42,9 MB senza `GOMEMLIMIT`, sotto i 50 MiB. Il
    mancato rispetto riguarda solo la misura su macOS arm64, dove il runtime e l'allocatore hanno
    pagine e soglie diverse.
  - La dispersione a 200 KiB è ampia (un picco a 25,4 MB): `memtest` campiona la RSS a intervalli
    e su una CPU lenta può non cogliere il massimo. La mediana è il valore da usare.
  - Prova di pressione con `max_concurrent: 10`, una esecuzione: picco 41,9 MB, 10 accettate e 40
    rifiutate, tutte le accettate complete; dopo 30 s la RSS è ancora 42,0 MB. La prova senza
    limite non è stata eseguita sul Pi.

### Correzione finale: il corpo inoltrato durante lo stream

La premessa della spec («il corpo serializzato resta vivo attraverso `res.Request`») era vera solo
a metà: azzerare `res.Request` non lo liberava, perché il `Transport` di `net/http` tiene la
richiesta in uscita, con il suo `Body` e il suo `GetBody`, finché la risposta non è finita. Con un
prompt da 16 MiB tenuto aperto dopo il primo evento l'heap vivo cresceva di 16,1 MiB. `b69b028`
dà al transport un lettore che lascia andare i byte appena li ha inviati, e un `GetBody` che legge
da un contenitore svuotato prima dell'inoltro: nella stessa prova l'heap vivo cresce di 0,1 MiB
(`TestEncodedBodyFreedDuringRelay`). I byte inviati restano identici, anche quando l'upstream
risponde prima di aver letto il corpo, e i redirect e i nuovi tentativi del transport li inviano
di nuovo.

`memtest`, stessa sessione, 5 esecuzioni (3 con `GOMEMLIMIT=48MiB`, dato all'ambiente di
`memtest`, che lo passa al gateway):

- 200 KiB: 53,8 (52,3–54,4) → 54,1 MB (53,3–54,7). Nessuna differenza misurabile.
- 200 KiB con `GOMEMLIMIT=48MiB`: 51,8 → 52,1 MB.
- 4 KiB: 26,7 → 26,2 MB.

Il picco di RSS si forma mentre le 50 richieste vengono lette e codificate, quando corpo letto,
campi decodificati e corpo serializzato sono vivi insieme; quello che si libera dopo, durante lo
stream, il runtime non lo restituisce subito al sistema. La correzione serve agli stream lunghi
che si sovrappongono a richieste nuove, non a questa prova. **Il criterio di uscita resta non
raggiunto**: 54,1 MB senza `GOMEMLIMIT`, contro una soglia di 50 MiB che non cambia.

## Fase 4

Misure del 2026-12-22, stessa macchina. Si confrontano la fine della fase 3 (`ce61558`) e
`182dca9`, l'ultimo commit di codice della fase 4, compilati con `make build`, con `memtest` e
`loadtest` (invariati fra le due revisioni) eseguiti nella stessa sessione, alternando i due
binari. Il `loadtest` usa `-mode sse -clients 10 -requests 5000 -chunk-delay 1ms -poll-stats 1s`:
il riscaldamento (20 coppie per client) mette 200 richieste nel registro prima di misurare.

- Nessuna risposta incompleta.
- Picco con 4 KiB: 26,1 → 26,7 MB (+0,6), entro i +2 MiB.
- Picco con 200 KiB: nelle prime 3 esecuzioni 52,5 (51,9–53,7) → 54,8 (53,4–54,9), cioè +2,3,
  oltre la soglia; altre 10 esecuzioni per revisione danno 54,0 → 53,8, e tutte le 13 insieme
  53,8 → 53,8. Lo scarto iniziale era variazione fra esecuzioni.
- Richieste/s con `-poll-stats 1s`: 223,1 → 223,2, entro il 5%.
- Il binario passa da 7,47 a 7,53 MiB (7896594 byte), entro gli 8.

## Limiti di queste misure

- In modo JSON il simulatore di `loadtest` invia subito gli header e poi aspetta: `header_ms`
  diretto non è confrontabile con quello del gateway. Primo byte e totale lo sono.
- Le richieste/s sono il ritmo delle richieste al gateway con quelle dirette alternate, non la
  portata massima del gateway.
- Heap vivo, goroutine e connessioni non si leggono dall'esterno senza un endpoint di debug, che
  non c'è: resta una lacuna rispetto a P1. L'heap della tabella sopra viene dalla traccia del GC.
- La prova di pressione sulla memoria (1 MiB con limite configurato) è nella sezione «Fase 3».
- Sul Raspberry Pi 3 c'è solo la memoria della fase 3: i tempi di `loadtest` sul Pi non sono misurati,
  e la fase 4 non è stata misurata sul Pi.
