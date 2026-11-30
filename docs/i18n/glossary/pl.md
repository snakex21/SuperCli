# Glosariusz: polski (pl)

Terminy ustalone dla obu katalogów (GUI i TUI). Zmieniaj termin wszędzie
naraz, nie w jednym ciągu.

| English | Polski | Uwagi |
|---|---|---|
| on / off | włączone / wyłączone | Przymiotnik zgadza się z rzeczownikiem: Pamięć: włączona, model [włączony], ustawienie włączone. Wartość ustawienia bez rzeczownika: rodzaj nijaki. W TUI skrót WŁ./WYŁ. |
| enabled / disabled | włączony / wyłączony | Jak wyżej (dostawca wyłączony, pakiet wyłączony). Przycisk: Włącz / Wyłącz. |
| auto | auto / automatycznie | Wartość: „auto”; zdanie: „automatycznie”, „wykrywany automatycznie”. |
| always / never | zawsze / nigdy | |
| Open / Close | Otwórz / Zamknij | Przyciski w trybie rozkazującym. |
| Run / Stop | Uruchom / Zatrzymaj | Nigdy „Stop” po angielsku. Zatrzymanie trwającej pracy: „Zatrzymaj trwającą odpowiedź”. |
| running / done / failed / queued / stopped | w toku / gotowe / nieudane / w kolejce / zatrzymane | Status: rodzaj nijaki. Agent: „pracuje”. Liczniki task.sum.*: 1 gotowy, 2 gotowe, 5 gotowych. |
| Running now / Generating | Aktywne teraz / Generuje | Panel boczny: rozmowy pracujące teraz w dowolnym projekcie; status tury. |
| Refresh / Reload | Odśwież / Wczytaj ponownie | Podgląd strony: „Odśwież”. |
| Reset (button) | Przywróć domyślne | „Przywróć wszystkie domyślne”. |
| Resets (usage limit) | Odnowienie | „odnowienie za 3 h”. Reset limitu ChatGPT (kredyt do wykorzystania): „reset”. |
| model | model | |
| provider | dostawca | Bez dopisku „AI”. |
| account | konto | „Zaloguj się do konta …”, „Wyloguj się”. |
| plan (subscription) | plan | „W ramach planu/subskrypcji”. |
| plan (agent) | plan / tryb planowania | |
| token / tok | token / tok | Skrót „tok” bez kropki; „tok/s”. |
| input / output | wejście / wyjście | Skróty: wej. / wyj.; „tokeny wejściowe/wyjściowe”. |
| cache / cached | cache / z cache | „Wejście z cache”, „cache promptu”, „cache KV”. |
| context | kontekst | context window: okno kontekstu; compaction: skracanie kontekstu; prune: przycinanie. |
| limit | limit | |
| usage | zużycie | Nigdy „użycie” w znaczeniu zużycia tokenów/limitów („użycie:” tylko dla składni poleceń). |
| cost / Free | koszt / bezpłatny, bezpłatnie | Nigdy „wydanie”. |
| session | rozmowa | „sesja” tylko dla logowania (Sesja Claude wygasła), przeglądarki i procesu programu. |
| worker | agent pomocniczy | Lm. agenci pomocniczy. |
| agent | agent | |
| orchestrator / coordinator | orkiestrator / koordynator | |
| delegation | delegowanie, delegacja | |
| task / step | zadanie / krok | |
| goal | cel | |
| reasoning / think | rozumowanie | Także „thinking”; nigdy „myślenie”. Poziomy: brak, minimalne, niskie, średnie, wysokie, bardzo wysokie (xhigh), maksymalne (max) — rodzaj nijaki (rozumowanie). Aktywność: „Rozumuje…”. |
| review | sprawdzanie | review model: model sprawdzający. |
| tool | narzędzie | |
| command | polecenie | Nie „komenda”. |
| memory | pamięć | Rodzaj żeński: Pamięć wyłączona. |
| skills | pakiety instrukcji | |
| preset (instructions) | zestaw | |
| settings | ustawienia | |
| online / offline | online / offline | |
| pool | pula | |
| credits (cr) | kredyty (kr.) | |
| checkpoint | punkt przywracania | |
| endpoint | endpoint | Base URL: bazowy URL. |
| request | żądanie | Nie „zapytanie”. |
| fallback (model) | model zapasowy | |
| retry | ponowienie, próba | „(próba 2/5)”. |
| inference | inferencja | |
| s, min, h, d | s, min, h, d | Liczba ze spacją: „5 min”, „2 h”. |

## Gramatyka

- Liczba mnoga: one / few / many (1 plik, 2 pliki, 5 plików, 22 pliki);
  `other` = forma many. Gdy kod składa liczbę z jednym słowem bez form
  mnogich, użyj etykiety z dwukropkiem: „Pliki: 5”, „modele: 12”.
- Unikaj form zależnych od płci użytkownika („cofasz”, nie „cofnąłeś”).
- Przyciski w trybie rozkazującym (Zapisz, Usuń), stany jako przymiotniki
  lub imiesłowy, opisy ustawień w 3. osobie („Pomija…”, „Pozwala…”).
