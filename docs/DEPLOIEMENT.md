# Déploiement sur le Raspberry Pi 3

Family Downloader s'installe **à côté de Family Planning**, sur le même Pi, comme un service indépendant (`playlist-downloader`). Il écoute uniquement en local (`127.0.0.1:8081`) ; l'accès public passe par le tunnel Cloudflare, comme le planning.

## 1. Prérequis

- Family Planning installé et fonctionnel (voir son `docs/DEPLOIEMENT.md`).
- De préférence un **OS 64 bits** (Raspberry Pi OS Lite 64 bits) : `deno`, nécessaire à YouTube, n'existe pas en ARM 32 bits.
- Les WAV finissent **sur l'ordinateur ou le téléphone de l'utilisateur**. Le Pi ne garde qu'une copie temporaire, le temps de convertir puis de servir le fichier (supprimée 30 min après la fin, 2 Go maximum par tâche). C'est inévitable : un navigateur ne peut pas récupérer lui-même l'audio de YouTube ou SoundCloud. Un **disque USB** pour ce tampon est facultatif ; il épargne la carte microSD si l'outil sert souvent (§6).

### 1.1 Partager la session de Family Planning

Le téléchargeur réutilise la connexion du planning. Par défaut, le navigateur n'envoie le cookie de session du planning qu'à l'adresse exacte du planning : `dl.familybass.com` ne le reçoit pas et ne sait donc pas qui est connecté. `FAMILY_PLANNING_COOKIE_DOMAIN=.familybass.com` demande au navigateur de l'envoyer aussi aux autres sous-domaines de `familybass.com`, dont le téléchargeur. Une seule connexion suffit alors pour les deux applications.

1. Déployer une version de Family Planning qui contient la session partageable (commit `feat(auth): session partageable avec le téléchargeur`), donc une release publiée **après** ce commit.
2. Dans `/etc/family-planning/env`, ajouter :
   ```
   FAMILY_PLANNING_COOKIE_DOMAIN=.familybass.com
   FAMILY_PLANNING_SECURE_COOKIES=true
   ```
3. `sudo systemctl restart family-planning`. Chacun devra se reconnecter une fois.

Sans cette variable, le cookie reste limité à l'hôte du planning et le téléchargeur ne voit personne de connecté (il affiche alors un message explicite au lieu de boucler sur la page de connexion).

## 2. Installation

```bash
curl -fsSL -o /tmp/update.sh https://raw.githubusercontent.com/FamilyBass/playlist-downloader/main/deploy/update.sh
sudo bash /tmp/update.sh            # dernière release (ou : sudo bash /tmp/update.sh v0.1.0)
```

Le script, idempotent :

- vérifie l'empreinte SHA-256 du binaire ;
- installe `ffmpeg` et `unzip` (apt), crée l'utilisateur système `playlist-downloader`, `/opt/playlist-downloader`, `/var/lib/playlist-downloader` ;
- installe `yt-dlp` et `deno` dans `/opt/playlist-downloader/bin` (`update-ytdlp.sh`) ;
- installe les unités systemd et active le timer quotidien de `yt-dlp` ;
- à la première installation, demande l'adresse publique du téléchargeur et la page de connexion du planning, puis crée `/etc/playlist-downloader/env` (jamais écrasé ensuite) ;
- redémarre le service, vérifie `/api/health` et **revient à la version précédente** si le service ne répond pas.

Vérifications :

```bash
systemctl status playlist-downloader
curl -s http://127.0.0.1:8081/api/health      # {"status":"ok","tools_ok":true}
journalctl -u playlist-downloader -n 50
```

`tools_ok: false` signifie que `yt-dlp` ou `ffmpeg` est introuvable (voir les chemins dans `/etc/playlist-downloader/env`).

## 3. Exposer le service (Cloudflare Tunnel)

Dans *Zero Trust → Networks → Tunnels*, sur le tunnel existant du planning, ajouter un *Public Hostname* :

- `dl.familybass.com` → type `HTTP` → URL `localhost:8081`.

Puis vérifier dans `/etc/playlist-downloader/env` :

```
FAMILY_DL_ALLOWED_ORIGIN=https://dl.familybass.com
FAMILY_DL_PLANNING_LOGIN_URL=https://planning.familybass.com/
```

(à adapter aux vrais noms d'hôte), puis `sudo systemctl restart playlist-downloader`. Ajouter les règles de *rate limiting* conseillées dans le README.

Rien n'est à ouvrir sur la box ni dans `ufw` : le tunnel est une connexion sortante.

## 4. Mises à jour

- **Manuelle** : `sudo /opt/playlist-downloader/deploy/update.sh` (dernière release) ou `… update.sh v0.2.0`.
- **Automatique** (toutes les 15 min, ne fait rien si la dernière release est déjà installée) :
  ```bash
  sudo systemctl enable --now playlist-downloader-update.timer
  journalctl -u playlist-downloader-update -n 20     # dernier passage
  ```
  Une release ne part en production que si la CI est verte (sinon aucun artefact n'est publié), et le contrôle de santé remet l'ancienne version en cas d'échec.
- Pas de base de données, donc **pas de sauvegarde** : une mise à jour interrompt seulement les téléchargements en cours.
- Les deux applications se mettent à jour indépendamment. Le seul contrat entre elles (`GET /api/auth/me` et le cookie) n'évolue que par ajout.

## 5. yt-dlp, YouTube et SoundCloud

`yt-dlp` casse régulièrement quand YouTube change : `playlist-downloader-ytdlp.timer` le met à jour chaque jour vers 5 h (avec `deno`), sans redémarrer le service.

```bash
sudo /opt/playlist-downloader/deploy/update-ytdlp.sh     # mise à jour immédiate
/opt/playlist-downloader/bin/yt-dlp --version
systemctl list-timers 'playlist-downloader*'
```

### Si YouTube demande « Sign in to confirm you're not a bot »

Le message apparaît dans l'IHM. Il faut alors fournir des cookies :

1. Créer un **compte Google dédié** (jamais un compte personnel : il peut être suspendu).
2. Dans une fenêtre de navigation privée, se connecter à YouTube avec ce compte, exporter les cookies au format Netscape (`cookies.txt`, par une extension de navigateur), puis fermer la fenêtre sans se déconnecter.
3. Sur le Pi (yt-dlp réécrit ce fichier : il doit être dans le dossier de données) :
   ```bash
   sudo install -o playlist-downloader -g playlist-downloader -m 600 cookies.txt /var/lib/playlist-downloader/cookies.txt
   echo 'FAMILY_DL_YTDLP_COOKIES=/var/lib/playlist-downloader/cookies.txt' | sudo tee -a /etc/playlist-downloader/env
   sudo systemctl restart playlist-downloader
   ```

SoundCloud ne demande rien.

## 6. Dossier de travail sur un disque USB

```bash
sudo mkdir -p /mnt/usb/playlist-downloader
sudo chown playlist-downloader: /mnt/usb/playlist-downloader && sudo chmod 700 /mnt/usb/playlist-downloader
sudo sed -i 's|^FAMILY_DL_WORK_DIR=.*|FAMILY_DL_WORK_DIR=/mnt/usb/playlist-downloader|' /etc/playlist-downloader/env
sudo systemctl edit playlist-downloader
```

Dans l'éditeur, ajouter (le service n'a le droit d'écrire que dans les dossiers listés) :

```ini
[Service]
ReadWritePaths=/mnt/usb/playlist-downloader
```

Puis `sudo systemctl restart playlist-downloader`. Monter le disque par UUID dans `/etc/fstab` avec l'option `nofail`.

## 7. Dépannage

| Symptôme | Piste |
|---|---|
| Retour en boucle sur la page de connexion, puis « Connecte-toi… » | `FAMILY_PLANNING_COOKIE_DOMAIN` absent ou différent côté planning (§1.1) |
| « Service d'authentification indisponible » | Family Planning arrêté ou `FAMILY_DL_PLANNING_URL` incorrecte |
| « Accès réservé aux bénévoles et organisateurs » | Compte `viewer` : changer le rôle dans Family Planning |
| « Origine de la requête refusée » | `FAMILY_DL_ALLOWED_ORIGIN` différente de l'adresse publique réelle |
| « Outil indisponible sur le serveur » | `yt-dlp` ou `ffmpeg` absent : relancer `update-ytdlp.sh`, `apt install ffmpeg` |
| « Aucun flux audio disponible » / erreurs 403 YouTube | Mettre à jour `yt-dlp` ; vérifier que `deno` est installé (`/opt/playlist-downloader/bin/deno --version`) |
| « Espace disque insuffisant » | Libérer de la place ou utiliser un disque USB (§6) |
| Service tué (mémoire) | `journalctl -u playlist-downloader` ; `MemoryMax=512M` dans l'unité, réduire `FAMILY_DL_MAX_TRACKS` |

Journal d'audit (qui a lancé quoi, conservé 30 jours) : `sudo ls /var/lib/playlist-downloader/audit/`.

## 8. Désinstallation

```bash
sudo systemctl disable --now playlist-downloader playlist-downloader-ytdlp.timer playlist-downloader-update.timer
sudo rm -f /etc/systemd/system/playlist-downloader*
sudo systemctl daemon-reload
sudo rm -rf /opt/playlist-downloader /var/lib/playlist-downloader /etc/playlist-downloader
sudo userdel playlist-downloader
```

Retirer aussi le *Public Hostname* dans Cloudflare.
