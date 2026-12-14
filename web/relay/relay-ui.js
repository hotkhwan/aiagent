// The "Relay (test)" panel (slice W2). Loaded by app.js only when the Relay (test) switch is on, after
// relay-client.js. TEST PATH ONLY: test data, GET /me and /snapshot, no mutation, nothing real over it.
// Plain DOM, no inline handlers or style attributes (CSP). No secret is written to the DOM: the panel shows
// the 6-digit code, a status and the server's JSON answer, never the ticket, token or any key.
/* global AiagentRelay, tr, h */
(function () {
  'use strict'
  let client = null
  let dlg = null
  let body = null
  let lastResult = null
  let busy = false
  let note = ''

  const MAX_SHOWN = 4000

  function errorText (cls) {
    switch (cls) {
      case 'bad_link': return tr('ลิงก์ไม่ถูกต้อง วางใหม่อีกครั้ง')
      case 'handshake': return tr('รหัสจับคู่ผิดหรือถูกใช้ไปแล้ว ขอลิงก์ใหม่จากเจ้าของ')
      case 'refused':
      case 'closed': return tr('เจ้าของไม่ยืนยัน หรือเลข 6 หลักไม่ตรง')
      case 'timeout': return tr('รอนานเกินไป')
      case 'connect': return tr('เชื่อมต่อรีเลย์ไม่ได้')
      default: return tr('จับคู่ไม่สำเร็จ')
    }
  }

  function stateBadge (s) {
    const text = {
      unsupported: tr('ไม่รองรับเบราว์เซอร์นี้'),
      not_paired: tr('ยังไม่ได้จับคู่'),
      pairing: tr('กำลังจับคู่…'),
      sas: tr('รอเจ้าของยืนยัน'),
      connecting: tr('กำลังเชื่อมต่อ…'),
      connected: tr('เชื่อมต่อแล้ว'),
      revoked: tr('ถูกเพิกถอนหรือเชื่อมต่อไม่ได้'),
      failed: tr('จับคู่ไม่สำเร็จ')
    }[s] || s
    return h('span', { class: 'relayState relayState-' + s, 'data-state': s, role: 'status' }, text)
  }

  async function run (fn) {
    if (busy) return
    busy = true
    note = ''
    render()
    try { await fn() } catch (e) { note = errorText(e && e.class) }
    busy = false
    render()
  }

  function render () {
    if (!body) return
    const s = client.state
    const kids = [
      h('p', { class: 'note relayTestNote' }, tr('ทดสอบเท่านั้น: ใช้ข้อมูลทดสอบ ห้ามใช้ข้อมูลจริงของลูกค้า')),
      h('div', { class: 'relayRow' }, stateBadge(s))
    ]
    if (s === 'unsupported') {
      kids.push(h('p', { class: 'relayMsg' }, tr('เบราว์เซอร์นี้ไม่มี X25519 ใน WebCrypto จึงใช้รีเลย์ทดสอบไม่ได้ (ไม่มีทางสำรอง) ใช้เบราว์เซอร์รุ่นใหม่')))
    } else if (s === 'not_paired' || s === 'failed') {
      if (s === 'failed' || note) kids.push(h('p', { class: 'relayMsg bad', role: 'alert' }, note || errorText(client.detail.class)))
      const input = h('input', { type: 'text', class: 'relayLink', id: 'relayLink', autocomplete: 'off', spellcheck: 'false', placeholder: tr('วางลิงก์จับคู่ที่ได้จากเจ้าของ'), 'aria-label': tr('ลิงก์จับคู่') })
      kids.push(
        h('label', { class: 'relayField', for: 'relayLink' }, h('span', null, tr('ลิงก์จับคู่')), input),
        h('div', { class: 'relayRow' }, h('button', {
          type: 'button',
          class: 'relayPair',
          disabled: busy ? '' : null,
          onclick: () => { const v = input.value; input.value = ''; run(() => client.pair(v, { onSas: () => render() })) }
        }, tr('จับคู่')))
      )
    } else if (s === 'pairing') {
      kids.push(h('p', { class: 'relayMsg' }, tr('กำลังจับคู่…')))
    } else if (s === 'sas') {
      kids.push(
        h('p', { class: 'relayMsg' }, tr('รหัส 6 หลัก (SAS)')),
        h('p', { class: 'relaySas', id: 'relaySas', 'aria-live': 'polite' }, client.detail.sas),
        h('p', { class: 'note' }, tr('บอกเลขนี้กับเจ้าของ แล้วให้เจ้าของพิมพ์ยืนยันที่หน้าเชื่อมต่อของเซิร์ฟเวอร์'))
      )
    } else if (s === 'connected' || s === 'connecting' || s === 'revoked') {
      if (s === 'revoked') kids.push(h('p', { class: 'relayMsg bad', role: 'alert' }, tr('เซิร์ฟเวอร์ไม่รับอุปกรณ์นี้อีกแล้ว หรือรีเลย์ปิดอยู่ จับคู่ใหม่ได้')))
      if (note) kids.push(h('p', { class: 'relayMsg bad', role: 'alert' }, note))
      const call = (path) => run(async () => { const r = await client.get(path); lastResult = { path, status: r.status, json: r.json } })
      kids.push(h('div', { class: 'relayRow' },
        h('button', { type: 'button', class: 'relayGet', id: 'relayGetMe', disabled: busy ? '' : null, onclick: () => call('/me') }, tr('โหลด /me')),
        h('button', { type: 'button', class: 'relayGet', id: 'relayGetSnapshot', disabled: busy ? '' : null, onclick: () => call('/snapshot') }, tr('โหลด /snapshot')),
        h('button', { type: 'button', class: 'ghost relayForget', id: 'relayForget', onclick: () => run(async () => { lastResult = null; await client.forget() }) }, tr('ลืมการจับคู่นี้'))
      ))
      if (lastResult) {
        let text = ''
        try { text = JSON.stringify(lastResult.json, null, 1) } catch (e) { text = '' }
        if (text.length > MAX_SHOWN) text = text.slice(0, MAX_SHOWN) + ' …'
        kids.push(h('p', { class: 'relayMsg', id: 'relayResultHead' }, 'GET ' + lastResult.path + ' → ' + lastResult.status), h('pre', { class: 'relayResult', id: 'relayResult' }, text))
      }
    }
    body.replaceChildren(...kids)
  }

  function build () {
    if (dlg) return
    body = h('div', { class: 'spBody relayBody' })
    dlg = h('dialog', { id: 'relayDlg', class: 'screenPop relayDlg' },
      h('div', { class: 'spHead' }, h('h2', null, 'Relay (test)'),
        h('form', { method: 'dialog' }, h('button', { class: 'ghost', 'aria-label': tr('ปิด') }, '✕'))),
      body)
    document.body.append(dlg)
  }

  async function open () {
    build()
    if (!dlg.open) dlg.showModal()
    render()
  }

  // start: called once by app.js after the scripts load. Reads (and removes) a pairing fragment from the
  // address bar, and reconnects with the stored keys when the browser is already paired.
  async function start () {
    if (client) return open()
    const R = AiagentRelay
    client = R.createRelayClient({ store: R.browserStore(), onState: () => render() })
    await client.init().catch(() => {})
    const frag = R.takePairFragment()
    await open()
    if (frag) run(() => client.pair(frag, { onSas: () => render() }))
    else if (client.state === 'connecting') run(() => client.connect())
  }

  window.AiagentRelayUI = Object.freeze({ start, open, state: () => (client ? client.state : 'off') })
})()
