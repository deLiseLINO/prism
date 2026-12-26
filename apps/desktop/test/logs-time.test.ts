import { afterEach, describe, expect, it } from 'vitest'
import { formatLogTime } from '../renderer/src/views/LogsView'

const originalTz = process.env.TZ

afterEach(() => {
  if (originalTz === undefined) delete process.env.TZ
  else process.env.TZ = originalTz
})

describe('formatLogTime', () => {
  it('returns - for invalid dates', () => {
    expect(formatLogTime('not-a-date')).toEqual({ label: '-', tooltip: 'not-a-date' })
    expect(formatLogTime('')).toEqual({ label: '-', tooltip: '' })
  })

  it('formats positive offset in local time with UTC offset and UTC time in tooltip', () => {
    process.env.TZ = 'Europe/Moscow'
    expect(formatLogTime('2026-12-26T15:40:05Z')).toEqual({
      label: '2026-12-26 18:40:05',
      tooltip: '2026-12-26 18:40:05 UTC+03:00 (15:40:05 UTC)',
    })
  })

  it('formats half-hour offset across a day change', () => {
    process.env.TZ = 'Asia/Kolkata'
    expect(formatLogTime('2026-12-26T22:15:30Z')).toEqual({
      label: '2026-12-27 03:45:30',
      tooltip: '2026-12-27 03:45:30 UTC+05:30 (22:15:30 UTC)',
    })
  })

  it('formats negative offset across a backward day change', () => {
    process.env.TZ = 'America/New_York'
    expect(formatLogTime('2026-12-26T02:10:05Z')).toEqual({
      label: '2026-12-25 21:10:05',
      tooltip: '2026-12-25 21:10:05 UTC-05:00 (02:10:05 UTC)',
    })
  })
})
