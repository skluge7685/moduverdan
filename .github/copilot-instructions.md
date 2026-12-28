# Moduverdan – Entwicklungsanweisungen für GitHub Copilot

Lies zu Beginn `DEV-HINWEISE.md` (lokal, nicht im Repo). Sie enthält Cluster-Zugänge und Betriebshinweise. Ergänze neue Erkenntnisse dort.

## Arbeitsweise und Tokenbudget

- Lies zu Beginn `AI-INBOX.md` und die für die Aufgabe relevanten Vorgaben. Erfasse neue Aufgaben mit messbaren Akzeptanzkriterien. Bearbeite die aktive Aufgabe und entferne ihren Eintrag erst nach erfolgreicher Verifikation.
- Starte mit `git status` und gezielter Suche. Öffne nur relevante Dateien und Abschnitte. Bündele unabhängige Lesezugriffe. Wiederhole Suchen oder Prüfungen nur bei neuen Erkenntnissen oder Änderungen.
- Setze die kleinste vollständige Lösung um. Nutze bestehende Schnittstellen, Muster und Bibliotheken. Halte den Diff klein. Vermeide Umbauten, Formatierungsänderungen und neue Abhängigkeiten außerhalb der Aufgabe.
- Bei kleinen Aufgaben direkt umsetzen. Bei Änderungen über mehrere Dienste oder mit Migrationen genügen vorab bis zu drei konkrete Arbeitsschritte. Entscheide reversible Details selbst. Frage bei fehlendem Zugang, unklarer Produktentscheidung mit größerer Tragweite oder irreversiblen Eingriffen.
- Melde Zwischenstände bei Blockaden, relevanten Entscheidungen oder erreichten Meilensteinen. Schließe mit Ergebnis, ausgeführten Prüfungen und offenen Punkten ab. Zeige Diffs und vollständige Logs auf Anfrage.

## Architektur und Sicherheit

- Halte Plattformdienste separat baubar und deploybar. Gemeinsame Schnittstellenverträge liegen in versionierten Paketen mit klarer Zuständigkeit. Vermeide unnötige Laufzeitabhängigkeiten zwischen Diensten.
- Verwende Go für Plattformdienste und den Kubernetes-Operator. Verwende React, TypeScript und Vite für Web-Shell und Modul-Frontends.
- Behandle Modulbundles, Manifeste, Images, SQL-Migrationen, Events und Runbooks als nicht vertrauenswürdig. Validiere sie vor Freigabe, Verarbeitung oder Ausführung. Lehne Modulinstallationen bei fehlender oder ungültiger Signatur, fehlenden Berechtigungsdeklarationen oder fehlenden Healthchecks ab.
- Prüfe Authentifizierung und Autorisierung serverseitig für jede geschützte Aktion. Das Ausblenden von UI-Elementen dient der Bedienung. Halte Zugangsdaten, private Schlüssel, Live-Tokens und umgebungsspezifische Kubeconfigs aus Git und Logs fern.
- Jedes Modul besitzt ein eigenes PostgreSQL-Schema und eine eigene Rolle. Modulübergreifende Kommunikation erfolgt über versionierte JetStream-Events oder ausdrücklich freigegebene Datenbankschnittstellen. Direkte HTTP-Aufrufe zwischen Modulen sind untersagt.
- Gestalte Migrationen und automatische Reparaturen wiederholbar und sicher bei Teilfehlern. Dokumentiere Rollback und Wiederherstellung. Prüfe beides praktisch, wenn die Änderung einen dieser Abläufe betrifft.

## Qualität und GitHub

- Ergänze bei Verhaltensänderungen gezielte Tests für den betroffenen Ablauf. Decke relevante Fehlerfälle ab, insbesondere bei Berechtigungen, Migrationen und Wiederholungen.
- Führe während der Umsetzung die kleinsten relevanten Test-, Lint- und Build-Befehle aus. Führe vor einem Meilenstein-Push alle lokal ausführbaren CI-Pflichtprüfungen aus und prüfe den Diff. Melde fehlgeschlagene oder nicht ausgeführte Prüfungen konkret. Halte die im Repository definierten Coverage-Grenzen ein.
- Aktualisiere die betroffene Dokumentation im selben Diff, wenn sich Schnittstellen, Einrichtung oder Betriebsabläufe ändern.
- Lokale Commits sind erlaubt. Pushe zu GitHub erst, wenn die Akzeptanzkriterien des Meilensteins erfüllt und die lokalen Prüfungen grün sind. Prüfe anschließend die GitHub Actions. Merge und Release setzen grüne Pflichtprüfungen voraus.
