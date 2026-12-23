// btoa/atob only handle Latin1: encoding a value with characters outside
// that range (accented passwords, pasted JSON keyfiles) throws, and the
// gateway stores UTF-8 bytes. Bridge through TextEncoder/TextDecoder so
// any string round-trips.
const utf8Encoder = new TextEncoder()
const utf8Decoder = new TextDecoder()

export function utf8ToBase64(str) {
  const bytes = utf8Encoder.encode(str)
  // Chunked conversion: String.fromCharCode(...bytes) overflows the call
  // stack for large inputs (config files, private keys).
  let bin = ''
  const CHUNK = 0x8000
  for (let i = 0; i < bytes.length; i += CHUNK) {
    bin += String.fromCharCode(...bytes.subarray(i, i + CHUNK))
  }
  return btoa(bin)
}

export function base64ToUtf8(encoded) {
  const bin = atob(encoded)
  const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0))
  return utf8Decoder.decode(bytes)
}
