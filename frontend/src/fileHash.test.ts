// @vitest-environment happy-dom
import { createHash } from 'node:crypto'
import { describe, expect, it } from 'vitest'
import { sha256File } from './fileHash'

const digestOfABC = 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'

describe('sha256File', () => {
  it('hashes a small file', async () => {
    const file = new File([new TextEncoder().encode('abc')], 'a.bin')
    await expect(sha256File(file)).resolves.toBe(digestOfABC)
  })

  it('stitches slices across the 4 MiB boundary', async () => {
    const bytes = new Uint8Array(5 * 1024 * 1024)
    const want = createHash('sha256').update(bytes).digest('hex')
    const seen: number[] = []
    const file = new File([bytes], 'big.bin')
    await expect(sha256File(file, { onProgress: (p) => seen.push(p) })).resolves.toBe(want)
    expect(seen).toEqual([80, 100])
  })

  it('stops between slices when the signal aborts', async () => {
    const ctrl = new AbortController()
    const file = new File([new Uint8Array(5 * 1024 * 1024)], 'big.bin')
    const pending = sha256File(file, {
      signal: ctrl.signal,
      onProgress: (pct) => {
        if (pct === 80) ctrl.abort()
      },
    })
    await expect(pending).rejects.toThrow('aborted')
  })
})
