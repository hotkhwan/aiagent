// A device static key held by WebCrypto as a NON-EXTRACTABLE X25519 CryptoKey. Noise only needs two
// DH results from the static key (ss and se), and deriveBits gives exactly that, so the private
// scalar never becomes bytes in JavaScript. A script running in the page can still USE the key
// while it runs (it cannot copy it out). The CryptoKey object can be stored in IndexedDB as is.
// Needs X25519 in WebCrypto: checked here in Node and in headless Chrome only.
const ALG = { name: 'X25519' };

export async function generateStaticKey(subtle = globalThis.crypto.subtle) {
  const pair = await subtle.generateKey(ALG, false, ['deriveBits']); // extractable: false
  return wrapStaticKey(pair, subtle);
}

// wrapStaticKey turns a {privateKey, publicKey} CryptoKeyPair (for example read back from IndexedDB)
// into the {publicKey, dh} interface of noise.mjs.
export async function wrapStaticKey(pair, subtle = globalThis.crypto.subtle) {
  const publicKey = new Uint8Array(await subtle.exportKey('raw', pair.publicKey));
  return {
    publicKey,
    pair,
    async dh(peerPublic) {
      const peer = await subtle.importKey('raw', peerPublic, ALG, false, []);
      return new Uint8Array(await subtle.deriveBits({ name: 'X25519', public: peer }, pair.privateKey, 256));
    },
  };
}
