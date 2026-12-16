#!/usr/bin/env bash
# Met à jour yt-dlp (et deno, le moteur JavaScript dont yt-dlp a besoin pour
# YouTube) dans /opt/playlist-downloader/bin, avec vérification SHA-256 et
# retour à la version précédente si le nouveau binaire ne démarre pas.
# yt-dlp casse régulièrement quand YouTube change : lancé chaque jour par
# playlist-downloader-ytdlp.timer. Le service n'a pas besoin de redémarrer.
#
# Usage : sudo /opt/playlist-downloader/deploy/update-ytdlp.sh
# Variables : BIN_DIR, SKIP_DENO=1 (ne pas installer deno)
set -euo pipefail

BIN_DIR="${BIN_DIR:-/opt/playlist-downloader/bin}"
log() { echo "[$(date '+%F %T')] $*"; }
die() { echo "ERREUR : $*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "lancer avec sudo."
mkdir -p "$BIN_DIR"

# Architecture du système (et non du noyau) : sur un Pi, Raspberry Pi OS
# 32 bits tourne souvent avec un noyau 64 bits (uname -m = aarch64) alors que
# les programmes 64 bits ne peuvent pas s'y exécuter.
ARCH="$(dpkg --print-architecture 2>/dev/null || uname -m)"
case "$ARCH" in
  arm64|aarch64) YTDLP_ASSET=yt-dlp_linux_aarch64; DENO_ASSET=deno-aarch64-unknown-linux-gnu.zip ;;
  armhf|armel|armv7l|armv6l) YTDLP_ASSET=yt-dlp_linux_armv7l; DENO_ASSET="" ;;
  amd64|x86_64) YTDLP_ASSET=yt-dlp_linux; DENO_ASSET=deno-x86_64-unknown-linux-gnu.zip ;;
  *) die "architecture non supportée : $ARCH" ;;
esac
log "Système $ARCH (noyau $(uname -m))."

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

# remplace DEST par NEW si NEW passe le test, en gardant DEST.prev
swap_in() {
  local new="$1" dest="$2" name="$3" out
  shift 3
  # Chemin explicite : un nom seul serait cherché dans le PATH, pas ici.
  case "$new" in /*) ;; *) new="$PWD/$new" ;; esac
  chmod 755 "$new"
  if ! out="$("$new" "$@" 2>&1)"; then
    echo "$out" | tail -n 5 >&2
    die "le nouveau $name ne démarre pas (message ci-dessus) : version actuelle conservée."
  fi
  [ -f "$dest" ] && cp -p "$dest" "$dest.prev"
  install -m 755 "$new" "$dest.new"
  mv -f "$dest.new" "$dest"
}

# --- yt-dlp -------------------------------------------------------------------
YTDLP_URL="https://github.com/yt-dlp/yt-dlp/releases/latest/download"
curl -fsSL -o SHA2-256SUMS "$YTDLP_URL/SHA2-256SUMS"
EXPECTED="$(awk -v f="$YTDLP_ASSET" '$2 == f || $2 == "*"f {print $1}' SHA2-256SUMS | head -n1)"
if [ -z "$EXPECTED" ] && [ "$YTDLP_ASSET" != yt-dlp ]; then
  # Pas de binaire autonome pour cette architecture : version Python (zipapp).
  log "$YTDLP_ASSET indisponible : version Python de yt-dlp."
  YTDLP_ASSET=yt-dlp
  EXPECTED="$(awk '$2 == "yt-dlp" || $2 == "*yt-dlp" {print $1}' SHA2-256SUMS | head -n1)"
fi
[ -n "$EXPECTED" ] || die "empreinte de $YTDLP_ASSET introuvable."
if [ "$YTDLP_ASSET" = yt-dlp ] && ! command -v python3 >/dev/null; then
  log "Installation de python3…"
  apt-get install -y python3 >/dev/null
fi
CURRENT="$(sha256sum "$BIN_DIR/yt-dlp" 2>/dev/null | awk '{print $1}' || true)"
if [ "$EXPECTED" = "$CURRENT" ]; then
  log "yt-dlp déjà à jour ($("$BIN_DIR/yt-dlp" --version 2>/dev/null || echo '?'))."
else
  curl -fsSL -o "$YTDLP_ASSET" "$YTDLP_URL/$YTDLP_ASSET"
  ACTUAL="$(sha256sum "$YTDLP_ASSET" | awk '{print $1}')"
  [ "$EXPECTED" = "$ACTUAL" ] || die "empreinte yt-dlp invalide (attendu $EXPECTED, obtenu $ACTUAL)."
  swap_in "$YTDLP_ASSET" "$BIN_DIR/yt-dlp" yt-dlp --version
  log "yt-dlp mis à jour : $("$BIN_DIR/yt-dlp" --version)."
fi

# --- deno (moteur JavaScript pour YouTube) ------------------------------------
if [ "${SKIP_DENO:-0}" = "1" ]; then
  exit 0
fi
if [ -z "$DENO_ASSET" ]; then
  log "deno n'existe pas pour ARM 32 bits : YouTube pourra être limité (préférer un OS 64 bits sur le Pi)."
  exit 0
fi
command -v unzip >/dev/null || { log "Installation de unzip…"; apt-get install -y unzip >/dev/null; }
DENO_URL="https://github.com/denoland/deno/releases/latest/download"
if ! curl -fsSL -o deno.sha256 "$DENO_URL/$DENO_ASSET.sha256sum"; then
  log "Empreinte de deno indisponible : deno non mis à jour."
  exit 0
fi
EXPECTED="$(awk '{print $1}' deno.sha256 | head -n1)"
if [ -f "$BIN_DIR/.deno.sha256" ] && [ "$(cat "$BIN_DIR/.deno.sha256")" = "$EXPECTED" ] && [ -x "$BIN_DIR/deno" ]; then
  log "deno déjà à jour ($("$BIN_DIR/deno" --version 2>/dev/null | head -n1 || echo '?'))."
  exit 0
fi
curl -fsSL -o "$DENO_ASSET" "$DENO_URL/$DENO_ASSET"
ACTUAL="$(sha256sum "$DENO_ASSET" | awk '{print $1}')"
[ -n "$EXPECTED" ] && [ "$EXPECTED" = "$ACTUAL" ] || die "empreinte deno invalide (attendu $EXPECTED, obtenu $ACTUAL)."
unzip -o -q "$DENO_ASSET" deno
swap_in deno "$BIN_DIR/deno" deno --version
echo "$EXPECTED" > "$BIN_DIR/.deno.sha256"
log "deno mis à jour : $("$BIN_DIR/deno" --version | head -n1)."
