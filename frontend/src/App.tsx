import { useEffect, useState } from 'react'
import { api, ApiError, isFinished, type AppConfig, type Job, type Session } from './api'
import Inspector from './components/Inspector'
import JobPanel from './components/JobPanel'

const LOGO = '/logo-family-bass.jpeg'
const REDIRECT_KEY = 'fd_login_redirect'

type Phase =
  | { kind: 'loading' }
  | { kind: 'unauth' }
  | { kind: 'denied'; message: string }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; user: Session }

/** Page de connexion de Family Planning, avec retour ici après connexion. */
function loginHref(cfg: AppConfig | null): string {
  if (!cfg?.login_url) return ''
  try {
    const u = new URL(cfg.login_url)
    u.searchParams.set('next', window.location.href)
    return u.toString()
  } catch {
    return ''
  }
}

export default function App() {
  const [cfg, setCfg] = useState<AppConfig | null>(null)
  const [phase, setPhase] = useState<Phase>({ kind: 'loading' })

  useEffect(() => {
    let cfgLoaded: AppConfig | null = null
    api
      .config()
      .then((c) => {
        cfgLoaded = c
        setCfg(c)
        return api.session()
      })
      .then((user) => {
        sessionStorage.removeItem(REDIRECT_KEY)
        setPhase({ kind: 'ready', user })
      })
      .catch((err) => {
        if (err instanceof ApiError && err.status === 401) {
          // Redirection automatique, une fois par minute au plus : si le cookie
          // partagé est mal configuré, on évite une boucle de redirections.
          const href = loginHref(cfgLoaded)
          const last = Number(sessionStorage.getItem(REDIRECT_KEY) || 0)
          if (href && Date.now() - last > 60_000) {
            sessionStorage.setItem(REDIRECT_KEY, String(Date.now()))
            window.location.replace(href)
            return
          }
          setPhase({ kind: 'unauth' })
        } else if (err instanceof ApiError && err.status === 403) {
          setPhase({ kind: 'denied', message: err.message })
        } else {
          setPhase({ kind: 'error', message: err instanceof Error ? err.message : 'Erreur inattendue' })
        }
      })
  }, [])

  if (phase.kind === 'loading') return <div className="center muted">Chargement…</div>

  if (phase.kind !== 'ready') {
    const href = loginHref(cfg)
    return (
      <div className="login">
        <img src={LOGO} alt="Family Bass" className="login-logo" />
        <h1>Family Downloader</h1>
        <p className="muted">Playlists YouTube et SoundCloud en WAV</p>
        <div className="card form">
          {phase.kind === 'unauth' && (
            <>
              <p>Connecte-toi avec ton compte <strong>Family Planning</strong> pour continuer.</p>
              {href ? (
                <a className="btn primary center-text" href={href}>Se connecter</a>
              ) : (
                <p className="alert info">Adresse de connexion non configurée (FAMILY_DL_PLANNING_LOGIN_URL).</p>
              )}
              <p className="muted small">
                Tu reviens sur cette page alors que tu es connecté au planning ? Déconnecte-toi du planning puis
                reconnecte-toi, et réessaie. Si ça continue, préviens un organisateur (réglage
                FAMILY_PLANNING_COOKIE_DOMAIN côté Family Planning).
              </p>
            </>
          )}
          {phase.kind === 'denied' && (
            <>
              <p className="alert error" role="alert">{phase.message}</p>
              <p className="muted small">L'accès au téléchargement est réservé aux bénévoles et aux organisateurs. Demande à un organisateur de changer ton rôle dans Family Planning.</p>
            </>
          )}
          {phase.kind === 'error' && (
            <>
              <p className="alert error" role="alert">{phase.message}</p>
              <button className="btn" onClick={() => window.location.reload()}>Réessayer</button>
            </>
          )}
        </div>
        <Footer />
      </div>
    )
  }

  return <Main cfg={cfg!} user={phase.user} />
}

function Main({ cfg, user }: { cfg: AppConfig; user: Session }) {
  const [job, setJob] = useState<Job | null>(null)
  const [restored, setRestored] = useState(false)

  // Au chargement, on reprend la dernière tâche encore disponible (page rechargée).
  useEffect(() => {
    api
      .jobs()
      .then((list) => setJob(list.find((j) => !isFinished(j)) ?? null))
      .catch(() => undefined)
      .finally(() => setRestored(true))
  }, [])

  const planningHome = cfg.login_url ? new URL(cfg.login_url).origin : ''

  return (
    <>
      <header className="header">
        <img src={LOGO} alt="Family Bass" className="header-logo" />
        <div className="brand">Family Downloader</div>
        <div className="header-user">
          <span className="muted small">{user.pseudo}</span>
          {planningHome && <a className="btn ghost small" href={planningHome}>Planning</a>}
        </div>
      </header>
      <main className="container">
        {!restored ? (
          <p className="muted">Chargement…</p>
        ) : job ? (
          <JobPanel key={job.id} initial={job} cfg={cfg} onClose={() => setJob(null)} />
        ) : (
          <Inspector cfg={cfg} onStarted={setJob} />
        )}
        <Footer />
      </main>
    </>
  )
}

function Footer() {
  return (
    <footer className="footer">
      Télécharger des contenus YouTube ou SoundCloud peut enfreindre leurs conditions d'utilisation et le droit
      d'auteur. Cet outil est réservé aux contenus dont tu détiens les droits ou qui sont librement diffusables
      (sets et mixes de l'association, morceaux sous licence libre…).
    </footer>
  )
}
