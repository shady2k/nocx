package serverpanel

// The applet's document and its script, served from the panel's own origin.
//
// THE SCRIPT IS A SEPARATE FILE because the policy is `script-src 'self'`: an
// inline <script> is refused by the engine, so the page cannot carry its own
// behaviour. Both are constants rather than embed.FS entries because the panel
// page is small, fixed, and belongs to the same measured decision as the
// policy — a file on disk could change under a running process.
//
// THE PAGE DRAWS WHAT THE RPC ANSWERS and nothing else. There is no second
// fetch, no origin arithmetic in the script, and no way for the frame to reach
// the core: the RPC it calls is its own origin's narrow lane.

// Page is the document the frame loads. The package owns it rather than taking
// it from a caller: its policy, its script path and its RPC are one measured
// decision, and a caller that could pass a different document could pass one
// whose script the policy refuses.
func Page() []byte { return []byte(pageDocument) }

// pageDocument is the framed document. No inline styles or scripts — the
// policy refuses both, and a page that looks right in a browser tab while the
// engine refuses it is the failure this spike exists to prevent.
const pageDocument = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Services</title>
<script src="app.js" defer></script>
</head>
<body>
<main id="panel" aria-live="polite">
<p id="state">Reading services…</p>
</main>
</body>
</html>
`

// pageScript asks the panel's own RPC and renders the answer.
//
// IT SAYS WHICH THING IS MISSING when the panel has nothing to show. An empty
// list and "there are no services on this host" are different facts, and a
// person reading the tab cannot tell them apart unless the page says so.
const pageScript = `'use strict';
(function () {
  var state = document.getElementById('state');
  var list = document.getElementById('services');

  function say(text) {
    if (state) { state.textContent = text; }
  }

  function draw(services) {
    if (!Array.isArray(services) || services.length === 0) {
      say('No services are loaded on this host.');
      return;
    }
    var host = document.getElementById('panel');
    if (!host) { return; }
    if (state) { state.remove(); }
    var ul = document.createElement('ul');
    ul.id = 'services';
    services.forEach(function (svc) {
      var li = document.createElement('li');
      li.setAttribute('data-active', String(svc.active || ''));
      li.textContent = svc.name + ' — ' + (svc.active || 'unknown') +
        (svc.description ? ' — ' + svc.description : '');
      ul.appendChild(li);
    });
    host.appendChild(ul);
  }

  function refused(reason) {
    // The reason is a code the panel package declares; the sentence is this
    // page's, because the panel's job is to name the fact, not to write UI.
    if (reason === 'helper required') {
      say('The host helper is not reachable, so services cannot be read.');
      return;
    }
    if (reason === 'tool missing') {
      say('The host helper answered, but systemctl was not found on that host.');
      return;
    }
    say('Services are unavailable: ' + (reason || 'unknown reason') + '.');
  }

  if (!window.fetch) {
    say('This webview cannot read services.');
    return;
  }
  window.fetch('rpc', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })
    .then(function (res) {
      if (!res.ok) { throw new Error('rpc ' + res.status); }
      return res.json();
    })
    .then(function (answer) {
      if (answer && answer.reason) { refused(answer.reason); return; }
      draw(answer ? answer.services : null);
    })
    .catch(function (err) {
      say('Services could not be read: ' + err.message + '.');
    });
})();
`
