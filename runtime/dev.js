'use strict';

(() => {
  const revision = document.getElementById('flint-dev').dataset.revision;
  const panel = document.createElement('aside');
  panel.id = 'flint-dev-error';
  panel.setAttribute('role', 'alert');
  panel.hidden = true;
  document.body.append(panel);

  let previous = '';
  function show(diagnostic) {
    const current = JSON.stringify(diagnostic);
    if (current === previous) return;
    previous = current;
    panel.hidden = !diagnostic;
    if (!diagnostic) return;
    const title = document.createElement('strong');
    title.textContent = 'Flint could not build this edit';
    const location = document.createElement('p');
    location.className = 'flint-dev-location';
    location.textContent = diagnostic.line ? [diagnostic.file, diagnostic.line, diagnostic.column].join(':') : diagnostic.file || '';
    const message = document.createElement('p');
    message.textContent = diagnostic.message;
    panel.replaceChildren(title, location, message);
    if (diagnostic.hint) {
      const hint = document.createElement('p');
      hint.textContent = diagnostic.hint;
      panel.append(hint);
    }
    if (diagnostic.source) {
      const excerpt = document.createElement('pre');
      const indent = diagnostic.source.slice(0, diagnostic.column - 1).replace(/[^\t]/g, ' ');
      excerpt.textContent = diagnostic.source + '\n' + indent + '^';
      panel.append(excerpt);
    }
  }

  async function poll() {
    try {
      const response = await fetch('/_flint/dev/status');
      if (!response.ok) throw new Error('Preview unavailable');
      const status = await response.json();
      if (status.revision && status.revision !== revision) {
        location.reload();
        return;
      }
      show(status.diagnostic);
    } catch {
      // A restarted preview server can accept the next poll.
    }
    setTimeout(poll, 250);
  }

  void poll();
})();
