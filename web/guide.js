// The usage page (/guide). It is static; the only live part is the manuals at
// its foot, which the service gives to a signed-in token only, so the links
// appear when this browser holds one (the page's own storage key).
(function () {
  var KEY = 'aiagentToken'
  function token () {
    try { return sessionStorage.getItem(KEY) || localStorage.getItem(KEY) || '' } catch (e) { return '' }
  }
  var t = token()
  if (!t) return
  var headers = { 'X-Aiagent-Token': t, 'X-Aiagent-Client': 'web' }
  var links = document.querySelectorAll('a[data-guide]')
  var note = document.getElementById('dlNote')
  var err = document.getElementById('dlErr')

  function download (name) {
    err.hidden = true
    fetch('/aiagent/api/guides/' + name, { headers: headers, cache: 'no-store' }).then(function (res) {
      if (!res.ok) throw new Error(String(res.status))
      return res.blob()
    }).then(function (blob) {
      var url = URL.createObjectURL(blob)
      var a = document.createElement('a')
      a.href = url
      a.download = 'aiagent-' + name + '.pdf'
      document.body.appendChild(a)
      a.click()
      a.remove()
      setTimeout(function () { URL.revokeObjectURL(url) }, 10000)
    }).catch(function () { err.hidden = false })
  }
  function show (admin) {
    if (note) note.hidden = true
    for (var i = 0; i < links.length; i++) {
      var name = links[i].getAttribute('data-guide')
      if (name.indexOf('admin-') === 0 && !admin) continue
      links[i].hidden = false
      links[i].addEventListener('click', function (e) { e.preventDefault(); download(this.getAttribute('data-guide')) })
    }
  }
  fetch('/aiagent/api/me', { headers: headers, cache: 'no-store' }).then(function (res) {
    if (!res.ok) throw new Error(String(res.status))
    return res.json()
  }).then(function (d) {
    var me = (d && (d.details || d.data)) || d || {}
    show(me.role === 'admin')
  }).catch(function () { /* not signed in here: the note stays */ })
})()
