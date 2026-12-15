import { useEffect, useState } from 'react'
import { api, eventsURL, fileURL, isFinished, zipURL, type AppConfig, type Job, type JobTrack } from '../api'
import { fmtBytes, fmtTime } from '../format'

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
  done: 'Prêt',
  error: 'Erreur',
  skipped: 'Ignoré',
}

/** Avancement d'un morceau : téléchargement 70 %, conversion 30 %. */
function trackProgress(t: JobTrack): number {
  switch (t.state) {
    case 'downloading':
      return t.progress * 0.7
    case 'converting':
      return 0.7 + t.progress * 0.3
    case 'pending':
      return 0
    default:
      return 1
  }
}

export default function JobPanel({ initial, cfg, onClose }: Props) {
  const [job, setJob] = useState(initial)
  const [gone, setGone] = useState(false)
  const [error, setError] = useState('')
  const [reconnect, setReconnect] = useState(0)
  const finished = isFinished(job)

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
        <p className="alert info">Ce téléchargement n'est plus disponible (annulé ou fichiers expirés).</p>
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
          {job.done > 0 && ` · ${job.done} prêt${job.done > 1 ? 's' : ''} (${fmtBytes(job.total_size)})`}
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
            <p className="muted small">
              Tu peux mettre ton téléphone en veille : le téléchargement continue, mais il est annulé si personne
              ne suit cette page pendant {cfg.abandon_minutes} minutes.
            </p>
          </>
        )}
        {finished && job.expires_at && job.done > 0 && (
          <p className="alert ok">
            Fichiers disponibles jusqu'à {fmtTime(job.expires_at)}, puis supprimés automatiquement du serveur.
          </p>
        )}
        {job.state === 'failed' && <p className="alert error">Aucun morceau n'a pu être téléchargé (voir le détail ci-dessous).</p>}
        {error && <p className="alert error" role="alert">{error}</p>}

        <div className="row wrap">
          {job.state === 'done' && (
            <a className="btn primary" href={zipURL(job.id)} download>
              Tout télécharger (.zip, {fmtBytes(job.total_size)})
            </a>
          )}
          {!finished && (
            <button className="btn danger" onClick={() => cancel('Annuler ce téléchargement ? Les fichiers déjà convertis seront supprimés.')}>
              Annuler
            </button>
          )}
          {finished && (
            <>
              <button className="btn" onClick={onClose}>Nouvelle playlist</button>
              {job.done > 0 && (
                <button className="btn danger" onClick={() => cancel('Supprimer les fichiers du serveur maintenant ?')}>
                  Supprimer les fichiers
                </button>
              )}
            </>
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
                {(t.state === 'downloading' || t.state === 'converting') && (
                  <div className="progress">
                    <span style={{ width: `${Math.round(trackProgress(t) * 100)}%` }} />
                  </div>
                )}
                {t.error && <span className="err small">{t.error}</span>}
              </div>
              {t.state === 'done' && (
                <a className="btn small" href={fileURL(job.id, t.index)} download={t.file_name}>
                  WAV · {fmtBytes(t.size ?? 0)}
                </a>
              )}
            </li>
          ))}
        </ul>
      </section>
    </>
  )
}
