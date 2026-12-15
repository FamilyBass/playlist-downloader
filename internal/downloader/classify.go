package downloader

import (
	"context"
	"errors"
	"strings"
)

// Messages présentables, choisis d'après la sortie d'erreur de yt-dlp.
var patterns = []struct {
	needles []string
	msg     string
}{
	{[]string{"confirm you're not a bot", "confirm you’re not a bot", "confirm that you're not a bot"},
		"YouTube demande une vérification anti-robot : il faut configurer un fichier de cookies sur le serveur (voir README)"},
	{[]string{"private video", "this video is private"}, "Vidéo privée"},
	{[]string{"confirm your age", "age-restricted", "age restricted", "inappropriate for some users"},
		"Contenu soumis à une limite d'âge (connexion YouTube requise)"},
	{[]string{"members-only", "join this channel", "available to this channel's members"}, "Contenu réservé aux membres de la chaîne"},
	{[]string{"not available in your country", "blocked it in your country", "geo restricted", "geo-restricted", "not made this video available in your country"},
		"Contenu bloqué dans ce pays"},
	{[]string{"premieres in", "live event will begin", "this live event"}, "Direct ou première pas encore disponible"},
	{[]string{"copyright claim", "copyright grounds"}, "Contenu retiré pour droits d'auteur"},
	{[]string{"video unavailable", "this video is unavailable", "has been removed", "does not exist", "http error 404", "404: not found", "track is not available", "no longer available"},
		"Contenu indisponible ou supprimé"},
	{[]string{"http error 429", "too many requests", "rate-limit", "rate limit"}, "Trop de requêtes vers la plateforme : réessayez plus tard"},
	{[]string{"http error 403", "forbidden"}, "Accès refusé par la plateforme (souvent temporaire : réessayez, ou mettez à jour yt-dlp)"},
	{[]string{"unsupported url", "no suitable extractor"}, "Adresse non prise en charge"},
	{[]string{"requested format is not available", "no video formats found", "no formats found"},
		"Aucun flux audio disponible (yt-dlp est peut-être à mettre à jour)"},
	{[]string{"timed out", "temporary failure in name resolution", "connection reset", "network is unreachable", "unable to download webpage", "getaddrinfo failed"},
		"Erreur réseau : réessayez plus tard"},
	{[]string{"no such option", "unrecognized arguments"}, "Version de yt-dlp incompatible : mise à jour nécessaire"},
}

// classify transforme l'échec d'un processus en UserError.
func classify(ctx context.Context, err error, stderr string) error {
	var ue *UserError
	if errors.As(err, &ue) {
		return ue
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &UserError{Msg: "Délai dépassé", Detail: stderr}
		}
		return context.Canceled
	}
	low := strings.ToLower(stderr)
	for _, p := range patterns {
		for _, n := range p.needles {
			if strings.Contains(low, n) {
				return &UserError{Msg: p.msg, Detail: lastLines(stderr, 5)}
			}
		}
	}
	return &UserError{Msg: "Échec du téléchargement", Detail: err.Error() + " : " + lastLines(stderr, 5)}
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
