# Family Downloader — Téléchargeur de playlists YouTube / SoundCloud en WAV

Application web légère, accessible depuis un navigateur, qui permet de coller l'URL d'une playlist (ou d'un titre) YouTube ou SoundCloud, de choisir les morceaux, puis de les récupérer en `.wav`.

**Pas de gestion de comptes propre** : l'authentification est **déléguée à Family Planning** (mêmes utilisateurs, mêmes mots de passe, même validation par un admin). Seuls les utilisateurs `active` ayant un rôle autorisé (par défaut `volunteer` et `admin`, jamais `viewer`) accèdent à l'application. Hors connexion, la seule page accessible est un écran invitant à se connecter.

Projet frère de Family Planning (dépôt séparé `playlist-downloader`, binaire et service `playlist-downloader`) : mêmes conventions, même Raspberry Pi 3, exposé via `familybass.com` (sous-domaine à confirmer, ex. `dl.familybass.com`).

## 1. Cible matérielle & contraintes d'architecture
- **Matériel cible :** Raspberry Pi 3 (1 Go de RAM, carte microSD), **partagé avec Family Planning** : l'appli doit rester discrète en RAM/CPU. Plus tard, éventuel déplacement sur le serveur Proxmox (LXC) : compiler aussi en `amd64`.
- **Livrable :** un seul exécutable Go statique (`CGO_ENABLED=0`, Linux `arm64` / `arm` / `amd64`) embarquant le frontend via `//go:embed`.
- **Dépendances externes (non embarquées, installées sur l'hôte) :** `yt-dlp` (binaire autonome `yt-dlp_linux_aarch64` / `yt-dlp_linux` ; sur ARMv7 32 bits, version zipapp + `python3`) et `ffmpeg`. Leurs chemins sont configurables. Le programme les vérifie au démarrage et expose leur état dans `/api/health`.
- **Pas de base de données.** Les tâches vivent en mémoire (perdues au redémarrage, c'est acceptable) et les fichiers dans un dossier temporaire. **Pas de règle de sauvegarde** (la rotation « 2 archives » de Family Planning ne s'applique pas ici).
- **Zéro service lourd :** pas de Docker multi-conteneurs, pas de Redis, pas de file de messages. Un service `systemd`.
- **Port :** distinct de Family Planning (ex. `127.0.0.1:8081`), jamais exposé directement : accès uniquement via le tunnel Cloudflare (ou Tailscale), aucun port ouvert sur la box.

## 2. Stack technique imposée
- **Backend :** Go, bibliothèque standard `net/http` (routage Go 1.22+), `os/exec` pour piloter `yt-dlp` et `ffmpeg`. Pas de gros framework.
- **Frontend :** React + TypeScript + Vite, **mobile-first**, build dans `frontend/dist`, embarqué dans le binaire. Fallback SPA : toute route non-API et non-fichier statique renvoie `index.html`.
- **Temps réel :** progression par **Server-Sent Events** (`/api/jobs/{id}/events`) avec un heartbeat toutes les ~15 s (Cloudflare coupe une réponse silencieuse après ~100 s).
- **CI/CD :** même schéma que Family Planning. GitHub Actions : tests, `npm ci && npm run build`, cross-compilation Go (`arm64`, `arm`, `amd64`), publication d'une Release avec empreinte SHA-256. Une CI rouge ne produit jamais d'artefact. `deploy/update.sh` (manuel + `--auto` via timer systemd, contrôle de santé `/api/health`, retour arrière automatique) est calqué sur celui de Family Planning.
- **Configuration uniquement par variables d'environnement** (préfixe `FAMILY_DL_`), aucun chemin ni URL en dur : le même binaire doit tourner sur le Pi, dans un LXC, ou dans un conteneur sans recompilation.

## 3. Authentification & autorisation (déléguées à Family Planning)
- **Principe** : le cookie de session de Family Planning est posé avec `Domain=.familybass.com` (`HttpOnly`, `Secure`, `SameSite=Lax`). Le navigateur l'envoie donc aussi à `dl.familybass.com`.
- **Vérification** : à chaque requête `/api/*`, le middleware `internal/auth` transmet le cookie (et lui seul) à `GET <FAMILY_DL_PLANNING_URL>/api/auth/me` et reçoit `{id, pseudo, role, status}`. Il autorise si `status = 'active'` **et** `role ∈ FAMILY_DL_ALLOWED_ROLES` (par défaut `admin,volunteer` ; un futur rôle `downloader` s'ajoutera simplement à cette liste). Les champs inconnus sont ignorés, un rôle inconnu est refusé.
- **Interface `Authenticator`** : le middleware ne dépend que d'une interface. L'implémentation « Family Planning » peut être remplacée plus tard (SSO, Cloudflare Access, Authelia…) sans toucher au reste. Une implémentation factice sert aux tests et au développement local (`FAMILY_DL_DEV_USER=pseudo:role`), **refusée au démarrage si l'adresse d'écoute n'est pas une adresse de boucle locale**.
- **Cache** : résultat mémorisé 30 à 60 s en RAM, clé = hash SHA-256 du cookie (jamais le cookie en clair, jamais sur disque). La révocation d'un compte ou d'un rôle prend donc effet en moins d'une minute.
- **Échec fermé** : si Family Planning ne répond pas (timeout court), répondre `503` et ne rien autoriser.
- **Réponses** : `401` si non connecté, `403` si connecté mais rôle non autorisé ou compte `pending`. Le front redirige un `401` vers `FAMILY_DL_PLANNING_LOGIN_URL?next=<url-du-téléchargeur>`.
- **Aucune** gestion de mot de passe, de session ni d'inscription dans ce projet. Demande de compte, validation, changement de rôle et suppression restent dans Family Planning.
- **CSRF** (cookie partagé entre sous-domaines) : toutes les routes qui modifient quelque chose exigent `Content-Type: application/json`, un en-tête `Origin` égal à `FAMILY_DL_ALLOWED_ORIGIN` (sinon `403`) et `SameSite=Lax`.
- **Variables d'environnement** : `FAMILY_DL_PLANNING_URL` (ex. `http://127.0.0.1:8080`), `FAMILY_DL_PLANNING_LOGIN_URL`, `FAMILY_DL_ALLOWED_ROLES`, `FAMILY_DL_ALLOWED_ORIGIN`, `FAMILY_DL_ADDR`, `FAMILY_DL_WORK_DIR`, `FAMILY_DL_YTDLP_PATH`, `FAMILY_DL_FFMPEG_PATH`, ainsi que les limites du §5.

## 4. Couplage avec Family Planning & indépendance des déploiements
- **Un seul contrat** entre les deux applications : le cookie de session `fp_session` (`Domain=.familybass.com`, réglé par `FAMILY_PLANNING_COOKIE_DOMAIN` côté planning) et `GET /api/auth/me`. Il évolue **uniquement par ajout** de champs. Toute rupture exige un nouvel endpoint supporté en parallèle. Family Planning protège ce contrat par le test `TestMeContractForDownloader`.
- **Sens unique** : le téléchargeur dépend de Family Planning, jamais l'inverse. Pas de base partagée, pas de secret partagé, pas de code partagé (les utilitaires communs sont copiés, pas mutualisés).
- **Pannes isolées** : le téléchargeur arrêté n'affecte pas Family Planning ; Family Planning arrêté bloque l'accès au téléchargeur (échec fermé) sans autre effet.
- **Mises à jour indépendantes** : dépôt, releases, timers de mise à jour et retours arrière distincts. Aucun ordre de déploiement imposé tant que le contrat est respecté.
- **Tests de contrat** : un test du middleware `auth` contre un faux `/api/me` reprenant exactement la réponse de Family Planning (fichier de référence versionné dans `internal/auth/testdata/`).
- **Portabilité** : tout est configurable par environnement (URL de Family Planning, chemins, adresses). Passer d'un Pi à un LXC, à une VM ou à Docker/k3s ne demande que de changer ces variables ; une image de conteneur devra inclure `yt-dlp` et `ffmpeg`.

## 5. Périmètre fonctionnel
### Parcours utilisateur (une seule page)
1. Se connecter via Family Planning si besoin (redirection automatique), puis revenir sur la page.
2. Coller une URL (playlist ou titre) YouTube / YouTube Music / SoundCloud.
3. **Analyser** : le backend liste les morceaux (`yt-dlp --flat-playlist -J`) sans rien télécharger : titre, artiste, durée, miniature. Le résultat (dont les URL des morceaux, revalidées) reste **côté serveur** 30 min ; le client ne renvoie ensuite que des numéros de morceaux.
4. Cocher / décocher les morceaux (tout sélectionné par défaut), voir la durée totale et une **estimation de taille WAV**.
5. **Télécharger** : lancement de la tâche, progression par morceau (en attente / téléchargement / conversion / terminé / erreur).
6. **Rien n'est stocké sur le Pi** : dès que le premier morceau est converti, le navigateur lance le téléchargement et reçoit les morceaux au fil de la conversion (un `.wav` pour un titre seul, sinon un `.zip` en compression `Store` construit à la volée). Chaque WAV est supprimé dès son envoi ; la conversion n'a jamais plus d'un morceau d'avance (au plus deux morceaux sur le disque). Un envoi interrompu annule la tâche : il faut la relancer (pas de reprise).
7. Les erreurs partielles (vidéo privée, supprimée, bloquée géographiquement) n'interrompent pas la tâche : elles sont affichées dans l'IHM et listées dans `ERREURS.txt` à la fin de l'archive.

### Règles de conversion
- Sortie par défaut : **WAV PCM 16 bits, 44,1 kHz, stéréo** ; option 48 kHz / 24 bits.
- L'IHM précise que la source est déjà compressée (AAC/Opus/MP3) : le WAV n'améliore pas la qualité, il sert à la compatibilité (logiciels de sono/DJ).
- Nom de fichier : `NN - Artiste - Titre.wav` (numéro d'ordre de la playlist), **assaini** (caractères interdits, longueur max, pas de `..`, pas de chemin).

### Limites et protection contre les abus
Les limites restent actives même avec l'authentification (défense en profondeur), **par utilisateur** et par IP :
- Liste blanche stricte d'hôtes d'URL (`youtube.com`, `www.youtube.com`, `music.youtube.com`, `youtu.be`, `soundcloud.com`, `on.soundcloud.com`), `https` uniquement.
- 1 tâche active globalement (2 en file d'attente), 1 conversion `ffmpeg` à la fois, **1 tâche active par utilisateur**.
- 50 morceaux max par tâche, 20 min max par morceau, volume max par téléchargement (2 Go), espace disque vérifié avant chaque morceau avec message clair.
- Limitation de débit par utilisateur et par IP (IP réelle lue dans `CF-Connecting-IP` derrière Cloudflare, comme dans Family Planning).
- Nettoyage automatique (suppression de chaque WAV dès son envoi, purge au démarrage, dossiers orphelins), annulation d'une tâche que plus personne ne suit, ou dont le téléchargement n'est pas lancé, depuis `FAMILY_DL_ABANDON_MINUTES` (10 min : un téléphone en veille quelques minutes ne perd rien). Le récapitulatif (sans fichiers) reste visible 30 min.
- **Traçabilité** : journal minimal (id utilisateur, date, hôte de l'URL, nombre de morceaux) conservé 30 jours, puis purgé. Il sert à identifier un usage abusif, sans garder plus que nécessaire.
- Règles Cloudflare en complément (rate limiting / WAF) à documenter dans le README.

## 6. Sécurité
- **Jamais de shell** : `exec.CommandContext` avec arguments séparés, séparation `--` avant l'URL, `--ignore-config`, `--no-exec`, `--no-playlist` quand on cible un titre seul. Aucune option `yt-dlp` ne vient du client.
- Dossier de travail dédié, un sous-dossier aléatoire (ID de tâche non devinable, 128 bits) par tâche. Les fichiers ne sont servis que par ID de tâche + index, jamais par chemin fourni par le client (anti path traversal), et **uniquement à l'utilisateur qui a créé la tâche** (ou à un `admin`).
- Timeouts sur chaque processus externe, sorties `stderr` bornées et jamais renvoyées brutes au client.
- En-têtes de sécurité (CSP stricte, `X-Content-Type-Options`, `Referrer-Policy`), pas de tracking, pas d'analytics tiers.
- Le téléchargeur n'a **aucun accès** à la base ni aux secrets de Family Planning : il ne lui parle qu'en HTTP local. Le port de Family Planning n'est jamais joignable depuis Internet autrement que par le tunnel.
- `/api/health` est publique mais ne renvoie que l'état du service ; versions et espace disque sont réservés aux admins.
- Unité `systemd` durcie : utilisateur dédié sans shell, `NoNewPrivileges`, `ProtectSystem=strict`, `ReadWritePaths` limité au dossier de travail, `PrivateTmp`, `MemoryMax` (ex. 400 Mo), `Nice`/`CPUWeight` bas pour ne jamais gêner Family Planning ; `ffmpeg` lancé avec `-threads 1` et `nice`.

## 7. Contraintes propres au Pi 3 et maintenance
- **Usure de la microSD** : les WAV pèsent ~10 Mo/min (un titre de 5 min ≈ 50 Mo ; une playlist de 50 titres ≈ 2,5 Go). **Aucun stockage des WAV** : envoi au fil de la conversion, au plus deux morceaux sur la carte à la fois, quelle que soit la taille de la playlist ; pas de `tmpfs` (1 Go de RAM).
- Construire le `.zip` **à la volée en streaming** (`archive/zip` sur le `ResponseWriter`) plutôt que d'écrire une archive de plus sur le disque.
- `yt-dlp` casse régulièrement quand YouTube/SoundCloud changent : c'est la principale fragilité. YouTube exige aussi un moteur JavaScript (**deno**, installé par `update-ytdlp.sh` sur arm64/amd64 ; absent en ARM 32 bits) et peut demander un fichier de cookies (`FAMILY_DL_YTDLP_COOKIES`) si le serveur est pris pour un robot. Aucune clé d'API YouTube ni SoundCloud n'est nécessaire. `deploy/update-ytdlp.sh` + timer `systemd` quotidien (téléchargement de la dernière release avec vérification du hash, retour arrière si `yt-dlp --version` échoue). La version de `yt-dlp` et la date du dernier téléchargement réussi sont visibles dans `/api/health` (admin). Le parsing du JSON de `yt-dlp` doit être tolérant (champs optionnels, champs inconnus ignorés).
- Même version de Go et mêmes conventions de dépôt que Family Planning ; Dependabot (ou Renovate) activé sur Go et npm dans les deux dépôts.
- Sur ARM 32 bits, `yt-dlp` en zipapp Python est lent à démarrer : privilégier `arm64` si l'OS du Pi le permet.

## 8. API (JSON, préfixe `/api`)
Toutes les routes sauf `/api/health` exigent une session valide.
| Méthode | Route | Rôle |
|---|---|---|
| `GET` | `/api/health` | Publique : état du service. Détails (versions, disque, file) pour les admins |
| `GET` | `/api/config` | Publique : URL de connexion de Family Planning, limites, formats |
| `GET` | `/api/session` | `{id, pseudo, role}` de l'utilisateur courant (pour l'IHM) |
| `POST` | `/api/inspect` | `{url}` → `{id, title, tracks[]…}` (sans téléchargement ; analyse gardée côté serveur) |
| `GET` | `/api/jobs` | Tâches de l'utilisateur (reprise après rechargement de la page) |
| `POST` | `/api/jobs` | `{inspection_id, items[], format}` → crée la tâche (`201`) |
| `GET` | `/api/jobs/{id}` | État de la tâche |
| `GET` | `/api/jobs/{id}/events` | Flux SSE (`event: job` à chaque changement, `: ping` toutes les 15 s, `event: gone`) |
| `GET` | `/api/jobs/{id}/download` | Envoi au fil de la conversion : `.wav` (un titre) ou `.zip` en streaming. Un seul navigateur par tâche ; `410` une fois envoyé (rien n'est conservé) |
| `DELETE` | `/api/jobs/{id}` | Annule (en attente / en cours) ou oublie le récapitulatif (terminée) |

## 9. Structure de dossiers attendue
```text
playlist-downloader/
├── cmd/playlist-downloader/main.go # Point d'entrée, flags/env, serveur HTTP, embed front
├── internal/
│   ├── config/                     # Port, dossier de travail, limites, chemins yt-dlp/ffmpeg
│   ├── auth/                       # Interface Authenticator, client Family Planning (/api/me), cache, middleware, contrôle Origin
│   ├── downloader/                 # Wrappers yt-dlp / ffmpeg (interface Tool), parsing JSON ; downloadertest/ = faux outil
│   ├── jobs/                       # File d'attente, état des tâches, propriété par utilisateur, remise des morceaux (Stream), nettoyage, annulation
│   ├── validate/                   # Liste blanche d'URL, assainissement des noms de fichiers
│   ├── ratelimit/                  # Limitation par utilisateur et par IP (CF-Connecting-IP)
│   ├── audit/                      # Journal minimal (id utilisateur, hôte, nombre de morceaux), rétention 30 jours
│   └── handlers/                   # Endpoints REST + SSE + envoi WAV/zip en streaming
├── frontend/                       # React + Vite + TypeScript
├── deploy/
│   ├── playlist-downloader.service # Unité systemd durcie
│   ├── playlist-downloader-update.timer / .service  # Mise à jour auto (update.sh --auto)
│   ├── playlist-downloader-ytdlp.timer / .service   # Mise à jour quotidienne de yt-dlp (+ deno)
│   ├── update-ytdlp.sh             # yt-dlp et deno : SHA-256 + retour arrière
│   └── update.sh                   # Install / mise à jour (+ --auto), vérif SHA-256, contrôle de santé
├── .github/workflows/build.yml     # Tests + build front + cross-compile (arm64, arm, amd64) + release
├── docs/DEPLOIEMENT.md
├── CLAUDE.md
└── go.mod
```

## 10. Tests
- Tests unitaires Go : validation d'URL (cas d'attaque : `file://`, `http://localhost`, sous-domaines piégés comme `youtube.com.evil.tld`, espaces/retours ligne), assainissement des noms, limites, TTL/nettoyage, annulation.
- Middleware `auth` avec un faux Family Planning : session valide, expirée, `pending`, rôle non autorisé ou inconnu, Family Planning injoignable (503), cache et expiration du cache, contrôle `Origin` et `Content-Type`, test de contrat sur la réponse de référence.
- Un utilisateur ne peut pas lire les fichiers d'une tâche d'un autre utilisateur.
- `yt-dlp` et `ffmpeg` derrière une **interface** avec une implémentation factice (`downloadertest`), et le binaire de test lui-même joue le rôle de faux `yt-dlp`/`ffmpeg` pour tester les vrais appels de processus : aucun test n'accède au réseau ni à YouTube.
- Frontend : `npm run build` et `tsc --noEmit` dans la CI.

## 11. Réserve juridique (à garder visible dans le README et en pied de page de l'IHM)
Télécharger des contenus YouTube/SoundCloud peut enfreindre leurs conditions d'utilisation et le droit d'auteur. L'outil est destiné à des contenus dont l'utilisateur détient les droits ou qui sont librement diffusables (sets et mixes de l'association, morceaux sous licence libre, etc.). L'IHM affiche un avertissement clair. Ne jamais ajouter de contournement de DRM ni de support pour des services de streaming payants.

## 12. Workflow Git
- Dépôt Git **séparé** de Family Planning.
- Faire un **commit Git local** (`git add` + `git commit`, **Conventional Commits** : `feat:`, `fix:`, `test:`, `ci:`, `docs:`, `chore:`…) dès qu'un bloc majeur est terminé et que ses tests/builds passent.
- **Ne jamais faire de `git push`** sans demande explicite de l'utilisateur.

## 13. Ordre de développement suggéré
1. ~~Prérequis dans Family Planning~~ : fait (cookie partagé `FAMILY_PLANNING_COOKIE_DOMAIN`, contrat `/api/auth/me`, `?next=` au login ; pas de nouveau rôle ni de migration SQL).
2. Squelette Go + `/api/health` + embed du front + fallback SPA.
3. `internal/auth` (interface, client `/api/me`, cache, middleware) avec ses tests.
4. Validation d'URL, puis `inspect`, puis un téléchargement/conversion d'un seul morceau.
5. File de tâches, SSE, annulation, TTL et nettoyage, propriété des tâches par utilisateur.
6. Zip en streaming, limites, limitation de débit.
7. IHM mobile-first (redirection de connexion, téléchargement).
8. `systemd`, `update.sh`, `update-ytdlp.sh`, CI et release, tunnel Cloudflare vers `127.0.0.1:8081`.