import { useMemo, useState, type FormEvent } from 'react'
import { api, ApiError, type AppConfig, type Inspection, type Job } from '../api'
import { fmtBytes, fmtDuration, fmtTotal, UNKNOWN_DURATION } from '../format'

interface Props {
  cfg: AppConfig
  onStarted: (job: Job) => void
}

export default function Inspector({ cfg, onStarted }: Props) {
  const [url, setUrl] = useState('')
  const [ins, setIns] = useState<Inspection | null>(null)
  const [selected, setSelected] = useState<Set<number>>(new Set())
  const [format, setFormat] = useState(cfg.formats[0]?.id ?? 'wav16')
  const [busy, setBusy] = useState<'' | 'inspect' | 'start'>('')
  const [error, setError] = useState('')

  const available = useMemo(() => (ins ? ins.tracks.filter((t) => !t.unavailable) : []), [ins])

  async function analyse(e: FormEvent) {
    e.preventDefault()
    setError('')
    setBusy('inspect')
    setIns(null)
    try {
      const res = await api.inspect(url.trim())
      setIns(res)
      setSelected(new Set(res.tracks.filter((t) => !t.unavailable).map((t) => t.index)))
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Erreur')
    } finally {
      setBusy('')
    }
  }

  async function start() {
    if (!ins) return
    setError('')
    setBusy('start')
    try {
      onStarted(await api.createJob(ins.id, [...selected].sort((a, b) => a - b), format))
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) setIns(null)
      setError(err instanceof Error ? err.message : 'Erreur')
    } finally {
      setBusy('')
    }
  }

  const toggle = (index: number) => {
    const next = new Set(selected)
    if (next.has(index)) next.delete(index)
    else next.add(index)
    setSelected(next)
  }

  const fmt = cfg.formats.find((f) => f.id === format) ?? cfg.formats[0]
  const chosen = ins ? ins.tracks.filter((t) => selected.has(t.index)) : []
  const unknown = chosen.some((t) => !t.duration)
  const seconds = chosen.reduce((s, t) => s + (t.duration || UNKNOWN_DURATION), 0)
  const bytes = seconds * (fmt?.bytes_per_second ?? 176400)
  const tooMany = chosen.length > cfg.max_tracks

  return (
    <>
      <h1>Télécharger une playlist</h1>
      <form className="card form" onSubmit={analyse}>
        <label>
          Adresse d'une playlist ou d'un titre YouTube / SoundCloud
          <input
            type="url"
            inputMode="url"
            required
            placeholder="https://www.youtube.com/playlist?list=…"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            autoComplete="off"
            spellCheck={false}
          />
        </label>
        <button className="btn primary" disabled={busy !== ''}>
          {busy === 'inspect' ? 'Analyse en cours… (jusqu’à une minute)' : 'Analyser'}
        </button>
        <p className="muted small">
          {cfg.max_tracks} morceaux maximum, {cfg.max_track_minutes} min maximum par morceau.
        </p>
      </form>

      {error && <p className="alert error" role="alert">{error}</p>}

      {ins && (
        <section className="card">
          <div className="row between wrap">
            <div>
              <h2>{ins.title || 'Sans titre'}</h2>
              <p className="muted small">
                {ins.tracks.length} morceau{ins.tracks.length > 1 ? 'x' : ''}
                {available.length < ins.tracks.length && ` · ${ins.tracks.length - available.length} non téléchargeable(s)`}
              </p>
            </div>
            {available.length > 1 && (
              <div className="row">
                <button type="button" className="btn small" onClick={() => setSelected(new Set(available.map((t) => t.index)))}>Tout</button>
                <button type="button" className="btn small" onClick={() => setSelected(new Set())}>Aucun</button>
              </div>
            )}
          </div>

          {ins.truncated && (
            <p className="alert info">Playlist trop longue : seuls les {ins.max_tracks} premiers morceaux sont proposés.</p>
          )}

          <ul className="tracks">
            {ins.tracks.map((t) => (
              <li key={t.index} className={'track' + (t.unavailable ? ' disabled' : '')}>
                <label className="track-select">
                  <input
                    type="checkbox"
                    checked={selected.has(t.index)}
                    disabled={!!t.unavailable}
                    onChange={() => toggle(t.index)}
                    aria-label={`Sélectionner ${t.title}`}
                  />
                </label>
                {t.thumbnail ? (
                  <img className="thumb" src={t.thumbnail} alt="" loading="lazy" referrerPolicy="no-referrer" />
                ) : (
                  <span className="thumb" aria-hidden="true" />
                )}
                <div className="track-info" onClick={() => !t.unavailable && toggle(t.index)}>
                  <span className="track-title" title={t.title}>
                    <span className="track-num">{t.index}.</span> {t.title}
                  </span>
                  <span className="muted small">
                    {[t.artist, fmtDuration(t.duration)].filter(Boolean).join(' · ')}
                    {t.unavailable && <span className="badge red">{t.unavailable}</span>}
                  </span>
                </div>
              </li>
            ))}
          </ul>

          <div className="summary">
            <label>
              Format
              <select value={format} onChange={(e) => setFormat(e.target.value)}>
                {cfg.formats.map((f) => (
                  <option key={f.id} value={f.id}>{f.label}</option>
                ))}
              </select>
            </label>
            <p className="muted small">
              {chosen.length} morceau{chosen.length > 1 ? 'x' : ''} · {unknown ? '≈ ' : ''}{fmtTotal(seconds)} · environ {fmtBytes(bytes)} en WAV
            </p>
            {tooMany && <p className="alert error">{cfg.max_tracks} morceaux maximum par téléchargement.</p>}
            <button className="btn primary" disabled={busy !== '' || chosen.length === 0 || tooMany} onClick={start}>
              {busy === 'start' ? 'Lancement…' : `Télécharger ${chosen.length} morceau${chosen.length > 1 ? 'x' : ''}`}
            </button>
            <p className="muted small">
              La source est déjà compressée (AAC, Opus ou MP3) : le WAV n'améliore pas la qualité, il sert à la
              compatibilité avec les logiciels de sono et de DJ.
            </p>
          </div>
        </section>
      )}
    </>
  )
}
