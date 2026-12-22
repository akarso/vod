# Zvendorowane biblioteki JS

Brak npm. Każdy plik: przypięta wersja, źródło i SHA256. CI (`scripts/verify-vendor.sh`) sprawdza sumy.

| plik | wersja | źródło | sha256 |
|---|---|---|---|
| alpine.min.js | 3.15.0 | https://cdn.jsdelivr.net/npm/alpinejs@3.15.0/dist/cdn.min.js | e041f1b639d1e6b2fc2736d8d7638a409afcd444a6ec90446f8f4e44fa36f406 |
| tus.min.js | 4.3.1 | https://cdn.jsdelivr.net/npm/tus-js-client@4.3.1/dist/tus.min.js | 8cbb1b63fccc3bba0ae73ad1deb160ce046c3750851d0c3e94921ae3ef070eb8 |

Aktualizacja: pobierz nowy plik, zmień wersję, źródło i sumę w jednym commicie.
Alpine.js: motywy i admin, interakcje bez bundlera (ADR-005).
tus-js-client: wznawialne wgrywanie nagrań w panelu (tylko strona tytułu).
