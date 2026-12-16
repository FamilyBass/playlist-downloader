export interface Format {
  id: string
  label: string
  sample_rate: number
  bytes_per_second: number
}

export interface AppConfig {
  login_url: string
  max_tracks: number
  max_track_minutes: number
  abandon_minutes: number
  formats: Format[]
}

export interface Session {
  id: number
  pseudo: string
  role: string
}

export interface TrackInfo {
  index: number
  title: string
  artist: string
  duration: number
  thumbnail?: string
  unavailable?: string
}

export interface Inspection {
  id: string
  title: string
  is_playlist: boolean
  truncated: boolean
  max_tracks: number
  tracks: TrackInfo[]
}

export type JobState = 'queued' | 'running' | 'done' | 'failed' | 'cancelled'
export type TrackState = 'pending' | 'downloading' | 'converting' | 'ready' | 'sending' | 'done' | 'error' | 'skipped'

export interface JobTrack {
  index: number
  title: string
  artist: string
  duration: number
  state: TrackState
  progress: number
  error?: string
  file_name?: string
  size?: number
}

export interface Job {
  id: string
  title: string
  format: string
  format_label: string
  state: JobState
  queue_position?: number
  created_at: string
  finished_at?: string
  /** Un morceau converti attend : le navigateur doit lancer le téléchargement. */
  ready: boolean
  /** Un navigateur reçoit déjà les fichiers. */
  streaming: boolean
  /** Un seul morceau : WAV direct plutôt qu'une archive zip. */
  single: boolean
  done: number
  failed: number
  total_size: number
  tracks: JobTrack[]
}

export const isFinished = (j: Job) => j.state === 'done' || j.state === 'failed' || j.state === 'cancelled'

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch('/api' + path, {
    method,
    credentials: 'same-origin',
    // Toute requête qui modifie doit être en JSON (protection CSRF côté serveur).
    headers: method !== 'GET' ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  })
  if (res.status === 204) return undefined as T
  const data = await res.json().catch(() => ({}))
  if (!res.ok) throw new ApiError(res.status, data.error ?? 'Erreur inattendue')
  return data as T
}

export const api = {
  config: () => request<AppConfig>('GET', '/config'),
  session: () => request<Session>('GET', '/session'),
  inspect: (url: string) => request<Inspection>('POST', '/inspect', { url }),
  jobs: () => request<Job[]>('GET', '/jobs'),
  job: (id: string) => request<Job>('GET', `/jobs/${id}`),
  createJob: (inspectionId: string, items: number[], format: string) =>
    request<Job>('POST', '/jobs', { inspection_id: inspectionId, items, format }),
  cancel: (id: string) => request<void>('DELETE', `/jobs/${id}`),
}

/** Envoi des fichiers au fil de la conversion (WAV seul ou zip). Rien n'est conservé sur le serveur. */
export const downloadURL = (jobId: string) => `/api/jobs/${jobId}/download`
export const eventsURL = (jobId: string) => `/api/jobs/${jobId}/events`
