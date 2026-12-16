# Family Downloader (playlist-downloader)

Application web légère de l'association Family Bass : on colle l'adresse d'une playlist (ou d'un titre) **YouTube** ou **SoundCloud**, on choisit les morceaux, et les fichiers **WAV** arrivent directement sur l'appareil de l'utilisateur (un WAV pour un titre, une archive `.zip` pour une playlist).

- Un seul binaire Go statique, frontend React embarqué, pensé pour un **Raspberry Pi 3** partagé avec [Family Planning](https://github.com/FamilyBass/planificateur-soirees).
- **Pas de comptes ici** : la connexion se fait avec son compte Family Planning (cookie de session partagé sur `.familybass.com`). Accès réservé aux rôles `volunteer` et `admin`.
- **Rien n'est stocké sur le serveur** : chaque morceau est converti, envoyé au navigateur puis supprimé aussitôt. La conversion n'a jamais plus d'un morceau d'avance, donc la carte SD ne contient que deux morceaux au plus, quelle que soit la taille de la playlist. Pas de base de données : les tâches vivent en mémoire.

Les règles du projet (architecture, sécurité, limites) sont dans [`claude.md`](claude.md). Le déploiement sur le Pi est décrit dans [`docs/DEPLOIEMENT.md`](docs/DEPLOIEMENT.md).

> **Réserve juridique.** Télécharger des contenus YouTube/SoundCloud peut enfreindre leurs conditions d'utilisation et le droit d'auteur. L'outil est destiné aux contenus dont l'utilisateur détient les droits ou qui sont librement diffusables (sets et mixes de l'association, morceaux sous licence libre…). L'IHM affiche cet avertissement en pied de page.

## Faut-il des jetons ou des clés d'API ?

**Non.** `yt-dlp` n'utilise ni l'API YouTube Data ni l'API SoundCloud : aucune clé à générer.

- **YouTube** : `yt-dlp` a besoin d'un moteur JavaScript (**deno**), installé automatiquement par `deploy/update-ytdlp.sh` sur un OS 64 bits. Si YouTube finit par prendre le serveur pour un robot (« Sign in to confirm you're not a bot »), il faudra fournir un fichier de **cookies** d'un compte Google dédié (`FAMILY_DL_YTDLP_COOKIES`, voir le guide de déploiement). Ce n'est pas nécessaire au départ depuis une connexion résidentielle.
- **SoundCloud** : rien à fournir pour les morceaux publics. Les morceaux réservés aux abonnés Go+ ne sont accessibles qu'en extrait de 30 secondes.

## Fonctionnement

1. Non connecté : redirection vers la page de connexion de Family Planning (`?next=` ramène ici).
2. **Analyser** une URL : liste des morceaux (titre, artiste, durée, miniature) sans rien télécharger. Les morceaux privés, en direct ou de plus de 20 minutes sont grisés.
3. **Télécharger** la sélection en WAV 16 bits / 44,1 kHz (ou 24 bits / 48 kHz) : progression en direct (SSE), un morceau à la fois, une tâche à la fois sur le serveur (file d'attente).
4. Dès que le premier morceau est converti, le navigateur lance le téléchargement : les morceaux arrivent au fil de la conversion (WAV seul, ou `.zip` construit à la volée). Les erreurs (vidéo privée, bloquée…) n'arrêtent pas la tâche : elles sont affichées et listées dans `ERREURS.txt` de l'archive.
5. Chaque WAV est étiqueté avec les informations complètes du morceau (titre, artiste, album et numéro de piste s'ils existent à la source — jamais le nom de la playlist —, genre, année, adresse d'origine en commentaire, pochette en JPEG de 600 px au plus dans l'étiquette ID3) : en RIFF INFO (Explorateur Windows…) et en ID3 (Rekordbox, Serato, Traktor…). Une playlist SoundCloud n'affiche d'abord qu'un titre provisoire tiré de l'adresse du morceau ; le vrai titre arrive au téléchargement.
6. Contrepartie : un téléchargement interrompu (connexion coupée, onglet du téléchargement annulé) ne peut pas reprendre, il faut le relancer.

Le WAV n'améliore pas la qualité (la source est déjà compressée en AAC/Opus/MP3) : il sert à la compatibilité avec les logiciels de sono et de DJ.

## Développement local

Prérequis : Go 1.26, Node 22, et pour de vrais téléchargements `yt-dlp` et `ffmpeg` dans le `PATH` (sous Windows : `winget install yt-dlp.yt-dlp Gyan.FFmpeg DenoLand.Deno`).

```bash
cd frontend && npm ci && npm run build && cd ..   # le binaire embarque frontend/dist
cp .env.exemple .env                              # puis décommenter FAMILY_DL_DEV_USER=dev:admin
go run ./cmd/playlist-downloader                  # http://127.0.0.1:8081
```

- `FAMILY_DL_DEV_USER=pseudo:role` remplace Family Planning par un utilisateur factice. Il est **refusé au démarrage** si l'adresse d'écoute n'est pas `127.0.0.1` / `localhost` / `::1`.
- Pour tester avec Family Planning : lancer le planning sur `:8080`, laisser `FAMILY_DL_DEV_USER` vide et ouvrir les deux sur `localhost` (les cookies ne dépendent pas du port).
- Frontend avec rechargement à chaud : `cd frontend && npm run dev` (http://localhost:5173, l'API est relayée vers `:8081`).

Tests (aucun accès réseau : `yt-dlp` et `ffmpeg` sont simulés) :

```bash
go vet ./... && go test ./...
cd frontend && npm run typecheck
```

## Configuration

Toutes les variables sont préfixées `FAMILY_DL_` (fichier `.env` en local, `/etc/playlist-downloader/env` sur le Pi). Voir [`.env.exemple`](.env.exemple).

| Variable | Défaut | Rôle |
|---|---|---|
| `FAMILY_DL_ADDR` | `127.0.0.1:8081` | Adresse d'écoute (locale : l'accès public passe par le tunnel) |
| `FAMILY_DL_WORK_DIR` | `work` | Morceaux en cours de conversion/envoi, deux au plus (purgé au démarrage) |
| `FAMILY_DL_DATA_DIR` | `data` | Journal d'audit, cache de yt-dlp |
| `FAMILY_DL_YTDLP_PATH` / `FAMILY_DL_FFMPEG_PATH` | `yt-dlp` / `ffmpeg` | Chemins des outils |
| `FAMILY_DL_YTDLP_COOKIES` | | Fichier `cookies.txt` (vérification anti-robot YouTube) |
| `FAMILY_DL_YTDLP_JS_RUNTIMES` | | Valeur de `--js-runtimes` (vide : deno trouvé dans le `PATH`) |
| `FAMILY_DL_PLANNING_URL` | `http://127.0.0.1:8080` | Family Planning, appel interne de `/api/auth/me` |
| `FAMILY_DL_PLANNING_LOGIN_URL` | | Page de connexion publique de Family Planning |
| `FAMILY_DL_SESSION_COOKIE` | `fp_session` | Nom du cookie de session de Family Planning |
| `FAMILY_DL_ALLOWED_ROLES` | `admin,volunteer` | Rôles autorisés |
| `FAMILY_DL_ALLOWED_ORIGIN` | (même hôte) | Origine attendue sur les requêtes qui modifient (ex. `https://dl.familybass.com`) |
| `FAMILY_DL_AUTH_CACHE_SECONDS` | `45` | Cache de la réponse de Family Planning |
| `FAMILY_DL_MAX_TRACKS` | `50` | Morceaux par tâche |
| `FAMILY_DL_MAX_TRACK_MINUTES` | `20` | Durée max d'un morceau |
| `FAMILY_DL_MAX_JOB_MB` | `2048` | Volume max d'un téléchargement (envoyé, pas stocké) |
| `FAMILY_DL_MIN_FREE_MB` | `1024` | Espace disque à toujours laisser libre sur la carte SD |
| `FAMILY_DL_MAX_QUEUED` | `2` | Tâches en file d'attente |
| `FAMILY_DL_JOB_TTL_MINUTES` | `30` | Conservation du récapitulatif d'une tâche terminée (aucun fichier) |
| `FAMILY_DL_ABANDON_MINUTES` | `10` | Annulation d'une tâche que plus personne ne suit, ou dont le téléchargement n'est jamais lancé |
| `FAMILY_DL_AUDIT_DAYS` | `30` | Conservation du journal d'audit |

## Sécurité (résumé)

- URL acceptées : YouTube et SoundCloud en `https` uniquement (liste blanche stricte), vérifiées avant tout appel à `yt-dlp`. Le client ne renvoie ensuite que des numéros de morceaux.
- Jamais de shell : arguments séparés, `--` avant l'URL, `--ignore-config`, `--no-exec`.
- Fichiers servis uniquement à l'utilisateur qui a lancé la tâche (ou à un admin), par identifiant aléatoire de 128 bits.
- CSRF : en-tête `Origin` + `Content-Type: application/json` exigés sur toute requête qui modifie.
- Limites par utilisateur et par IP (IP réelle via `CF-Connecting-IP` derrière Cloudflare), une tâche active par utilisateur, file d'attente bornée, un seul navigateur par tâche, espace disque vérifié avant chaque morceau.
- Journal d'audit minimal (id utilisateur, date, hôte, nombre de morceaux), purgé après 30 jours.
- Service systemd durci, priorité basse : Family Planning reste prioritaire sur le Pi.

### Règles Cloudflare conseillées

En complément des limites de l'application (*Security → WAF → Rate limiting rules*) :

- `http.host eq "dl.familybass.com" and starts_with(http.request.uri.path, "/api/inspect")` : 20 requêtes / minute / IP, blocage 10 min.
- `http.host eq "dl.familybass.com" and http.request.uri.path eq "/api/jobs" and http.request.method eq "POST"` : 5 requêtes / minute / IP.

Servir de gros fichiers audio via le proxy Cloudflare peut poser question sur l'offre gratuite : à surveiller si l'usage augmente.

## Publier une version

```bash
git tag v0.1.0 && git push origin v0.1.0   # la CI teste, compile (arm64, arm, amd64) et publie la release
```

Sur le Pi : `sudo /opt/playlist-downloader/deploy/update.sh v0.1.0` (ou automatique avec le timer, voir le guide).
