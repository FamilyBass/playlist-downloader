import { useEffect, useRef, useState } from 'react'
import { api, downloadURL, eventsURL, isFinished, type AppConfig, type Job, type JobTrack } from '../api'
import { fmtBytes } from '../format'

interface Props {
  initial: Job
  cfg: AppConfig
  onClose: () => void
}

const STATE_LABEL: Record<Job['state'], string> = {
  queued: 'En file d’attente',
  running: 'Téléchargement en cours',
  done: 'Terminé',
  failed: 'Échec',
  cancelled: 'Annulé',
}

const TRACK_LABEL: Record<JobTrack['state'], string> = {
  pending: 'En attente',
  downloading: 'Téléchargement',
  converting: 'Conversion WAV',
  ready: 'Prêt à envoyer',
  sending: 'Envoi',
  done: 'Envoyé',
  error: 'Erreur',
  skipped: 'Ignoré',
}

/** Avancement d'un morceau : téléchargement 50 %, conversion 20 %, envoi 30 %. */
function trackProgress(t: JobTrack): number {
  switch (t.state) {
    case 'pending':
      return 0
    case 'downloading':
      return t.progress * 0.5
    case 'converting':
      return 0.5 + t.progress * 0.2
    case 'ready':
      return 0.7
    case 'sending':
      return 0.7 + t.progress * 0.3
    default:
      return 1
  }
}

/** Lance le téléchargement natif du navigateur (enregistré directement sur l'appareil). */
function startDownload(jobId: string) {
  const a = document.createElement('a')
  a.href = downloadURL(jobId)
  a.download = ''
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}

export default function JobPanel({ initial, cfg, onClose }: Props) {
  const [job, setJob] = useState(initial)
  const [gone, setGone] = useState(false)
  const [error, setError] = useState('')
  const [reconnect, setReconnect] = useState(0)
  const triggered = useRef(false)
  const finished = isFinished(job)

  // Dès que le premier morceau est converti, le navigateur lance le
  // téléchargement : les fichiers arrivent au fil de la conversion et ne
  // restent pas sur le serveur. Si le navigateur bloque ce lancement
  // automatique, le bouton « Lancer le téléchargement » reste affiché.
  useEffect(() => {
    if (job.ready && !job.streaming && !triggered.current) {
      triggered.current = true
      startDownload(job.id)
    }
  }, [job.id, job.ready, job.streaming])

  // Flux de progression (SSE). Le navigateur se reconnecte seul après une
  // coupure réseau ; si le flux est fermé (tâche disparue, session expirée),
  // on vérifie l'état puis on retente.
  useEffect(() => {
    if (finished || gone) return
    const es = new EventSource(eventsURL(job.id))
    let timer: number | undefined
    es.addEventListener('job', (e) => {
      const j = JSON.parse((e as MessageEvent).data) as Job
      setJob(j)
      if (isFinished(j)) es.close()
    })
    es.addEventListener('gone', () => {
      es.close()
      setGone(true)
    })
    es.onerror = () => {
      if (es.readyState !== EventSource.CLOSED) return
      timer = window.setTimeout(() => {
        api
          .job(job.id)
          .then((j) => {
            setJob(j)
            setReconnect((n) => n + 1)
          })
          .catch(() => setGone(true))
      }, 3000)
    }
    return () => {
      es.close()
      window.clearTimeout(timer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job.id, finished, gone, reconnect])

  // Retour sur la page (téléphone sorti de veille) : rafraîchit l'état.
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === 'visible' && !finished && !gone) setReconnect((n) => n + 1)
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [finished, gone])

  async function cancel(confirmMsg: string) {
    if (!window.confirm(confirmMsg)) return
    setError('')
    try {
      await api.cancel(job.id)
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Erreur')
    }
  }

  if (gone) {
    return (
      <section className="card">
        <h2>{job.title}</h2>
        <p className="alert info">
          Ce téléchargement n'existe plus : il a été annulé, interrompu ou n'a jamais été récupéré. Relance-le si besoin.
        </p>
        <button className="btn primary" onClick={onClose}>Nouvelle playlist</button>
      </section>
    )
  }

  const total = job.tracks.length
  const overall = total ? job.tracks.reduce((s, t) => s + trackProgress(t), 0) / total : 0

  return (
    <>
      <h1>{STATE_LABEL[job.state]}</h1>
      <section className="card">
        <h2>{job.title}</h2>
        <p className="muted small">
          {total} morceau{total > 1 ? 'x' : ''} · {job.format_label}
          {job.done > 0 && ` · ${job.done} envoyé${job.done > 1 ? 's' : ''} (${fmtBytes(job.total_size)})`}
          {job.failed > 0 && ` · ${job.failed} en erreur`}
        </p>
        {!finished && (
          <>
            <div className="progress big" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(overall * 100)}>
              <span style={{ width: `${Math.round(overall * 100)}%` }} />
            </div>
            {job.state === 'queued' && (
              <p className="alert info">
                Position {job.queue_position ?? '?'} dans la file : le serveur traite un téléchargement à la fois.
              </p>
            )}
            {job.ready && !job.streaming && (
              <p className="alert info">
                Le premier morceau est prêt. Si le téléchargement n'a pas démarré tout seul, lance-le :
              </p>
            )}
            {job.streaming ? (
              <p className="muted small">
                Les morceaux arrivent dans ton dossier Téléchargements au fil de la conversion
                {job.single ? '' : ' (une seule archive .zip)'}. Rien n'est gardé sur le serveur : si le
                téléchargement est interrompu, il faut le relancer.
              </p>
            ) : (
              <p className="muted small">
                Garde cette page ouverte : le téléchargement démarre dès que le premier morceau est converti. Sans
                récupération pendant {cfg.abandon_minutes} minutes, la tâche est annulée.
              </p>
            )}
          </>
        )}
        {job.state === 'done' && (
          <p className="alert ok">
            {job.failed > 0
              ? `Terminé : ${job.done} morceau${job.done > 1 ? 'x' : ''} envoyé${job.done > 1 ? 's' : ''}, ${job.failed} en erreur (liste dans ERREURS.txt de l'archive).`
              : 'Terminé : tout a été envoyé. Vérifie ton dossier Téléchargements.'}{' '}
            Plus rien n'est conservé sur le serveur.
          </p>
        )}
        {job.state === 'failed' && <p className="alert error">Aucun morceau n'a pu être téléchargé (voir le détail ci-dessous).</p>}
        {error && <p className="alert error" role="alert">{error}</p>}

        <div className="row wrap">
          {job.ready && !job.streaming && (
            <button className="btn primary" onClick={() => startDownload(job.id)}>
              Lancer le téléchargement
            </button>
          )}
          {!finished && (
            <button className="btn danger" onClick={() => cancel('Annuler ce téléchargement ?')}>
              Annuler
            </button>
          )}
          {finished && (
            <button className="btn" onClick={onClose}>Nouvelle playlist</button>
          )}
        </div>
      </section>

      <section className="card">
        <ul className="tracks">
          {job.tracks.map((t) => (
            <li key={t.index} className="track">
              <div className="track-info">
                <span className="track-title" title={t.title}>
                  <span className="track-num">{t.index}.</span> {t.title}
                </span>
                <span className="muted small">
                  {t.artist}
                  <span className={'badge' + (t.state === 'done' ? ' green' : t.state === 'error' ? ' red' : '')}>
                    {TRACK_LABEL[t.state]}
                  </span>
                </span>
                {(t.state === 'downloading' || t.state === 'converting' || t.state === 'sending') && (
                  <div className="progress">
                    <span style={{ width: `${Math.round(trackProgress(t) * 100)}%` }} />
                  </div>
                )}
                {t.error && <span className="err small">{t.error}</span>}
              </div>
              {t.state === 'done' && t.size ? <span className="muted small">{fmtBytes(t.size)}</span> : null}
            </li>
          ))}
        </ul>
      </section>
    </>
  )
}
