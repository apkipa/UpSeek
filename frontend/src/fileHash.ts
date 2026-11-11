import { createSHA256 } from 'hash-wasm'

const CHUNK = 4 * 1024 * 1024

// hash-wasm streams, so a multi-GB file never has to be held in memory the way
// crypto.subtle.digest would require; its WASM SHA-256 is also several times
// faster than a JavaScript implementation on files this size.
export async function sha256File(
  f: File,
  opts: { signal?: AbortSignal; onProgress?: (pct: number) => void } = {},
): Promise<string> {
  const hash = await createSHA256()
  hash.init()
  for (let off = 0; off < f.size; off += CHUNK) {
    if (opts.signal?.aborted) throw new DOMException('aborted', 'AbortError')
    const buf = await f.slice(off, Math.min(off + CHUNK, f.size)).arrayBuffer()
    hash.update(new Uint8Array(buf))
    opts.onProgress?.(((off + buf.byteLength) / f.size) * 100)
    // Yield so the progress bar can paint between slices.
    await new Promise((resolve) => setTimeout(resolve, 0))
  }
  return hash.digest('hex')
}
