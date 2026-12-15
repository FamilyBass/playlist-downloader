/** 3:25, 1:02:03 ; « ? » si la durée est inconnue. */
export function fmtDuration(seconds: number): string {
  if (!seconds || seconds <= 0) return '?'
  const s = Math.round(seconds)
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${sec}` : `${m}:${sec}`
}

/** Durée totale lisible : « 1 h 05 », « 42 min ». */
export function fmtTotal(seconds: number): string {
  const m = Math.round(seconds / 60)
  if (m < 60) return `${m} min`
  return `${Math.floor(m / 60)} h ${String(m % 60).padStart(2, '0')}`
}

const nf = new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 1 })

export function fmtBytes(n: number): string {
  if (n >= 1024 ** 3) return `${nf.format(n / 1024 ** 3)} Go`
  if (n >= 1024 ** 2) return `${Math.round(n / 1024 ** 2)} Mo`
  return `${Math.max(1, Math.round(n / 1024))} Ko`
}

const tf = new Intl.DateTimeFormat('fr-FR', { hour: '2-digit', minute: '2-digit' })
export const fmtTime = (iso: string) => tf.format(new Date(iso))

/** Durée inconnue comptée 5 minutes dans les estimations (comme le serveur). */
export const UNKNOWN_DURATION = 300
