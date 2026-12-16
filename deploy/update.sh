#!/usr/bin/env bash
# Installe ou met à jour Family Downloader sur le Raspberry Pi depuis une Release
# GitHub : téléchargement, vérification SHA-256, remplacement du binaire,
# redémarrage, contrôle de santé et retour arrière automatique en cas d'échec.
# Fonctionne aussi pour la toute première installation (utilisateur, dossiers,
# ffmpeg, yt-dlp, unités systemd, fichier d'environnement).
#
# Usage : sudo /opt/playlist-downloader/deploy/update.sh [tag]   (défaut : dernière release)
#         sudo /opt/playlist-downloader/deploy/update.sh --auto  (timer : ne fait rien si déjà à jour)
# Variables : GITHUB_REPO
#
# Pas de base de données : aucune sauvegarde n'est nécessaire (les tâches en
# cours sont perdues au redémarrage, c'est accepté).
set -euo pipefail

REPO="${GITHUB_REPO:-FamilyBass/playlist-downloader}"
INSTALL_DIR="/opt/playlist-downloader"
SERVICE="playlist-downloader"
APP_USER="playlist-downloader"
DATA_DIR="/var/lib/playlist-downloader"
ENV_DIR="/etc/playlist-downloader"
ENV_FILE="$ENV_DIR/env"
UNITS="playlist-downloader.service playlist-downloader-ytdlp.service playlist-downloader-ytdlp.timer playlist-downloader-update.service playlist-downloader-update.timer"

AUTO=0
TAG="latest"
case "${1:-}" in
  --auto) AUTO=1 ;;
  "") ;;
  *) TAG="$1" ;;
esac

log() { echo "[$(date '+%F %T')] $*"; }
die() { echo "ERREUR : $*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "lancer avec sudo."

case "$(uname -m)" in
  aarch64|arm64) ARCH=arm64 ;;
  armv7l|armv6l|armhf) ARCH=arm ;;
  x86_64|amd64) ARCH=amd64 ;;
  *) die "architecture non supportée : $(uname -m)" ;;
esac
ASSET="playlist-downloader-linux-$ARCH"

if [ "$TAG" = "latest" ]; then
  TAG="$(curl -fsSL -H 'Accept: application/vnd.github+json' "https://api.github.com/repos/$REPO/releases/latest" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n1)"
  [ -n "$TAG" ] || die "impossible de connaître la dernière release de $REPO."
fi
[[ "$TAG" =~ ^v[0-9A-Za-z.+-]+$ ]] || die "tag invalide : $TAG"

INSTALLED="$(cat "$INSTALL_DIR/VERSION" 2>/dev/null || true)"
if [ "$AUTO" -eq 1 ]; then
  [ -f "$ENV_FILE" ] || die "première installation à faire à la main (sans --auto)."
  if [ "$INSTALLED" = "$TAG" ]; then
    log "Déjà à jour ($TAG)."
    exit 0
  fi
fi
log "Installation de $TAG (installé : ${INSTALLED:-aucune})."

BASE="https://github.com/$REPO/releases/download/$TAG"
RAW="https://raw.githubusercontent.com/$REPO/$TAG/deploy"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

log "Téléchargement de $ASSET…"
if ! curl -fsSL -o "$ASSET" "$BASE/$ASSET" || ! curl -fsSL -o "$ASSET.sha256" "$BASE/$ASSET.sha256"; then
  die "$ASSET absent de la release $TAG : la compilation (GitHub Actions) est sans doute encore en cours ou a échoué. Réessayer dans quelques minutes, ou installer la version précédente : sudo bash $0 <tag>."
fi
EXPECTED="$(awk '{print $1}' "$ASSET.sha256")"
ACTUAL="$(sha256sum "$ASSET" | awk '{print $1}')"
[ -n "$EXPECTED" ] && [ "$EXPECTED" = "$ACTUAL" ] || die "empreinte invalide (attendu $EXPECTED, obtenu $ACTUAL)."
log "Empreinte SHA-256 vérifiée."

# --- Préparation (idempotente : sans effet si déjà fait) ---------------------
need_pkg() { command -v "$1" >/dev/null || { log "Installation de $2…"; apt-get install -y "$2" >/dev/null; }; }
need_pkg ffmpeg ffmpeg
need_pkg unzip unzip
id "$APP_USER" >/dev/null 2>&1 || useradd --system --home "$DATA_DIR" --shell /usr/sbin/nologin "$APP_USER"
mkdir -p "$INSTALL_DIR/deploy" "$INSTALL_DIR/bin" "$DATA_DIR/work" "$ENV_DIR"
chown "$APP_USER": "$DATA_DIR" "$DATA_DIR/work"
chmod 750 "$DATA_DIR"

# Scripts et unités systemd à la version demandée (update.sh mis à jour ici ne
# s'applique qu'au lancement suivant).
for f in update.sh update-ytdlp.sh; do
  curl -fsSL -o "$f" "$RAW/$f"
  install -m 755 "$f" "$INSTALL_DIR/deploy/$f"
done
RELOAD=0
for u in $UNITS; do
  curl -fsSL -o "$u" "$RAW/$u"
  if ! cmp -s "$u" "/etc/systemd/system/$u"; then
    install -m 644 "$u" "/etc/systemd/system/$u"
    RELOAD=1
  fi
done
[ "$RELOAD" -eq 0 ] || systemctl daemon-reload

# Fichier d'environnement : créé une seule fois, jamais écrasé.
if [ ! -f "$ENV_FILE" ]; then
  log "Première installation : création de $ENV_FILE"
  read -r -p "Adresse publique du téléchargeur [https://dl.familybass.com] : " ORIGIN
  read -r -p "Page de connexion de Family Planning [https://planning.familybass.com/] : " LOGIN
  ORIGIN="${ORIGIN:-https://dl.familybass.com}"
  LOGIN="${LOGIN:-https://planning.familybass.com/}"
  umask 027
  cat > "$ENV_FILE" <<EOF
# Family Downloader : configuration (voir README.md pour toutes les variables).
FAMILY_DL_ADDR=127.0.0.1:8081
FAMILY_DL_WORK_DIR=$DATA_DIR/work
FAMILY_DL_DATA_DIR=$DATA_DIR
FAMILY_DL_YTDLP_PATH=$INSTALL_DIR/bin/yt-dlp
FAMILY_DL_FFMPEG_PATH=/usr/bin/ffmpeg
# Family Planning (même Pi) : appel interne de /api/auth/me
FAMILY_DL_PLANNING_URL=http://127.0.0.1:8080
FAMILY_DL_PLANNING_LOGIN_URL=$LOGIN
FAMILY_DL_ALLOWED_ORIGIN=$ORIGIN
FAMILY_DL_ALLOWED_ROLES=admin,volunteer
EOF
  chown root:"$APP_USER" "$ENV_FILE"
  chmod 640 "$ENV_FILE"
fi

# yt-dlp : installé une première fois ici, puis mis à jour chaque jour par le timer.
if [ ! -x "$INSTALL_DIR/bin/yt-dlp" ]; then
  "$INSTALL_DIR/deploy/update-ytdlp.sh"
fi
systemctl enable --now playlist-downloader-ytdlp.timer >/dev/null 2>&1 || true

# --- Remplacement du binaire, redémarrage, contrôle de santé ----------------
BIN="$INSTALL_DIR/playlist-downloader"
[ -f "$BIN" ] && cp -p "$BIN" "$WORK/previous"
install -m 755 "$ASSET" "$BIN.new"
mv -f "$BIN.new" "$BIN"   # remplacement atomique

ADDR="$(sed -n 's/^FAMILY_DL_ADDR=//p' "$ENV_FILE" | tail -n1)"
ADDR="${ADDR:-127.0.0.1:8081}"
case "$ADDR" in :*) ADDR="127.0.0.1$ADDR" ;; 0.0.0.0:*) ADDR="127.0.0.1:${ADDR##*:}" ;; esac
HEALTH="http://$ADDR/api/health"

healthy() {
  for _ in $(seq 1 20); do
    curl -fsS --max-time 2 "$HEALTH" >/dev/null 2>&1 && return 0
    sleep 1
  done
  return 1
}

log "Redémarrage du service…"
systemctl enable "$SERVICE" >/dev/null 2>&1 || true
systemctl restart "$SERVICE"
if ! healthy; then
  echo "Le service ne répond pas sur $HEALTH (voir : journalctl -u $SERVICE -n 50)." >&2
  if [ -f "$WORK/previous" ]; then
    echo "Retour à la version précédente (${INSTALLED:-inconnue})." >&2
    install -m 755 "$WORK/previous" "$BIN"
    systemctl restart "$SERVICE" || true
  fi
  exit 1
fi
echo "$TAG" > "$INSTALL_DIR/VERSION"
log "Terminé : $SERVICE $TAG est actif et répond."
