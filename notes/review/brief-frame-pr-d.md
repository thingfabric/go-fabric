# Brief-Rahmen PR D (alle Wellen)

Gilt für jeden Implementierer-Brief von PR D; Welle 1 lief damit (2026-12-08).

- Repo: go-fabric (Go, Matter-Gerätebibliothek). Lies zuerst `CLAUDE.md` im Worktree (Regeln: matter.js ist Goldstandard, Zitate `// Mirrors matter.js …`, kein Deprecation-Fenster vor v1.0.0 — kein `Deprecated:`, keine Weiterleitungsnamen; Lizenzkopf in neuen .go-Dateien).
- Plan: `notes/review/plan-pr-d.md` — lies §1 (nur die genannten Unterabschnitte), deinen Brief in §2, deine Zeilen in §3 und §4.2. §1 ist die Fable-Faktnotiz: jede Aussage über matter.js/connectedhomeip, die du in Code-Kommentare, CHANGELOG oder Notizen schreibst, muss dort stehen (mit ihrer Zeile). Steht sie dort nicht: nicht erfinden — als „Referenzfrage offen" im Report melden. Pins: matter.js `../matter.js` @ db91886cbe, chip `../connectedhomeip` @ 6170af8461b; Lesen erlaubt, aber neue Referenzaussagen nur als Frage im Report.
- Lies, was der Brief nennt; keine Baum-Erkundung darüber hinaus. Slices statt ganzer Dateien (`sed -n`, `grep -n`).
- Arbeite nur in deinem Worktree und nur in deinen exklusiven Pfaden (Tabelle §2). Musst du eine fremde Datei anfassen (z. B. einen Aufrufer), minimal und im Report benennen.
- Je Entscheidung ein Commit auf deinem Branch. **Commits tragen keine `Co-Authored-By`- oder sonstigen Attributionszeilen.** Nicht pushen, kein PR.
- Eine Zeile je Bruch/Änderung unter `[Unreleased]` in `CHANGELOG.md` (apidiff-check verlangt je Bruch eine Zeile, `Makefile:132-134`), mit Migration für Hosts.
- Entscheidungen, die du selbst triffst (nicht im Plan), im Report unter „Angenommene Entscheidungen" (Frage, Optionen, Wahl, Grund, Umkehrkosten) — der Koordinator trägt sie in §4.2 ein. Kritische Fragen (Sicherheit lockern, Divergenz auf Sicherheitspfad) nicht selbst entscheiden: im Report melden.
- Formatieren mit `go run mvdan.cc/gofumpt@v0.12.0 -w <dateien>`.
- Guards am Ende im Hintergrund mit Summary-Log (HEAD + eine `exit`-Zeile je Guard): `make ci` (enthält cover-check, reachability-check, apidiff-check, testparity-check) und `make ci-net`. Neue Tests verschieben `script/reachability/inventory.json` (`make reachability`) und `script/citecheck/drift.json` (`make cite-report`) — regenerieren und mitcommitten. Ratschen in demselben Commit anpassen, Diff lesen. Logs nur per `grep` (FAIL, DATA RACE, `_test.go:`) öffnen. Der mdns-Test auf macOS ist ein bekannter Fremdfehler — benennen, nicht fixen. Außerdem `go test -race -count=1` für deine Pakete.
- Report (fest): je Punkt des Briefs: was getan, Commit-SHA; Guards mit HEAD und exit je Guard; Abweichungen vom Plan; Angenommene Entscheidungen; Ausgelassenes; offene Fragen (inkl. Referenzfragen); `by_design`-Kandidaten; Konsumenten-relevante Brüche (Bezeichner) für das Host-Issue. Kurz, Deutsch.
