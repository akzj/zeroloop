export type ImageRef = { format: 4; direction: 'user' | 'assistant'; version: string; wrapped: string; count: number; digest: string }
export type ImageKey = { key: string; ref: ImageRef }
export type SealedImages = { ref: ImageRef; sealed: string }

function base64(bytes: Uint8Array) {
  let text = ''
  for (let i = 0; i < bytes.length; i += 0x4000) {
    text += String.fromCharCode(...bytes.subarray(i, i + 0x4000))
  }
  return btoa(text)
}

// Re-encode pixels locally to remove source filenames, EXIF and location metadata.
async function pixels(file: File): Promise<Uint8Array> {
  const bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' })
  try {
    const { width, height } = bitmap
    if (!width || !height || width > 8192 || height > 8192 || width * height > 16_000_000) {
      throw new Error('Image exceeds the 16 megapixel or 8192-pixel side limit.')
    }
    const canvas = document.createElement('canvas')
    canvas.width = width
    canvas.height = height
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('Cannot prepare images in this browser.')
    ctx.drawImage(bitmap, 0, 0)
    const format = file.type === 'image/jpeg' ? 'image/jpeg' : 'image/png'
    const blob = await new Promise<Blob>((resolve, reject) => canvas.toBlob(
      result => result ? resolve(result) : reject(new Error('Image conversion failed.')), format, 0.94,
    ))
    return new Uint8Array(await blob.arrayBuffer())
  } finally {
    bitmap.close()
  }
}

export async function sealImages(key: ImageKey, workspace: string, agent: string, id: string, text: string, images: Uint8Array[]): Promise<SealedImages> {
  const count = images.length
  if (count > 4 || (!count && !text.trim())) throw new Error('Write a message or attach an image.')
  const encoder = new TextEncoder()
  const { version, wrapped } = key.ref
  if (encoder.encode(text).length > 8192) throw new Error('Message exceeds 8192 bytes.')
  if (key.ref.format !== 4 || key.ref.direction !== 'user' || key.ref.count !== count || !/^[0-9a-f]{32}$/.test(version) || !wrapped) throw new Error('Invalid image grant.')
  const binding = encoder.encode(['zeroloop-message-v4', workspace, agent, id, 'user', version, count].join('\n'))
  const raw = Uint8Array.from(atob(key.key), c => c.charCodeAt(0))
  key.key = ''
  if (raw.length !== 32) throw new Error('Invalid image key.')
  const dataKey = await crypto.subtle.importKey('raw', raw, 'AES-GCM', false, ['encrypt']).finally(() => raw.fill(0))
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const plain = encoder.encode(JSON.stringify({ text, images: images.map(base64) }))
  try {
    if (plain.length + 28 > 12 * 1024 * 1024) throw new Error('Images are too large after conversion. Send fewer or smaller images.')
    const encrypted = await crypto.subtle.encrypt({ name: 'AES-GCM', iv, additionalData: binding }, dataKey, plain)
    const bytes = new Uint8Array(iv.length + encrypted.byteLength)
    bytes.set(iv)
    bytes.set(new Uint8Array(encrypted), iv.length)
    return { ref: { format: 4, direction: 'user', version, wrapped, count, digest: '' }, sealed: base64(bytes) }
  } finally { plain.fill(0) }
}

export async function prepareImages(getKey: () => Promise<ImageKey>, ws: string, agent: string, id: string, text: string, files: File[]) {
  const data: Uint8Array[] = []
  try {
    let total = 0
    for (const file of files) {
      const bytes = await pixels(file)
      data.push(bytes)
      total += bytes.length
      if (total > 9 * 1024 * 1024) throw new Error('Images are too large after conversion. Send fewer or smaller images.')
    }
    return await sealImages(await getKey(), ws, agent, id, text, data)
  } finally { data.forEach(bytes => bytes.fill(0)) }
}
