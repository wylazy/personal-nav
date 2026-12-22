// Progressive enhancement only: every page is server-rendered and works
// through normal links/forms. This script adds keyboard focus, live
// filtering on the home page, delete confirmations, and drag ordering.
(function () {
  if (document.body.dataset.theme === 'system' && matchMedia('(prefers-color-scheme: dark)').matches) {
    document.body.classList.add('dark');
  }

  // Inline handlers would be blocked by the CSP (script-src 'self'),
  // so wire these behaviours here instead.
  document.querySelector('#addressMode')?.addEventListener('change', (event) => {
    event.target.form?.submit();
  });
  document.addEventListener('error', (event) => {
    const img = event.target;
    if (img instanceof HTMLImageElement && img.classList.contains('link-icon')) {
      const box = img.closest('.icon');
      img.remove();
      if (box && !box.textContent.trim()) box.textContent = box.dataset.letter || '?';
    }
  }, true);

  document.querySelectorAll('form[data-confirm]').forEach((form) => {
    form.addEventListener('submit', (event) => {
      if (!confirm(form.dataset.confirm)) event.preventDefault();
    });
  });

  const input = document.querySelector('#searchInput');
  const form = document.querySelector('#searchForm');
  if (!input || !form) return;

  let engines = [];
  try { engines = JSON.parse(form.dataset.engines || '[]'); } catch { engines = []; }

  function commandUrl(query) {
    const match = query.trim().match(/^(\S+)\s+(.+)$/);
    if (!match) return '';
    const engine = engines.find((e) => e.prefix.toLowerCase() === match[1].toLowerCase());
    return engine ? engine.template.replaceAll('{q}', encodeURIComponent(match[2])) : '';
  }

  function visibleCards() {
    return [...document.querySelectorAll('.card')].filter((card) => card.style.display !== 'none');
  }

  input.addEventListener('input', () => {
    const query = input.value.trim().toLowerCase();
    document.querySelectorAll('.card').forEach((card) => {
      card.style.display = !query || (card.dataset.search || '').includes(query) ? '' : 'none';
    });
  });

  form.addEventListener('submit', (event) => {
    const url = commandUrl(input.value);
    if (url) {
      event.preventDefault();
      window.open(url, '_blank', 'noopener');
      return;
    }
    const first = visibleCards()[0];
    if (first && input.value.trim()) {
      event.preventDefault();
      first.querySelector('.card-link')?.click();
    }
  });

  addEventListener('keydown', (event) => {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
      event.preventDefault();
      input.focus();
      input.select();
    }
  });

  let dragId = '';
  document.querySelectorAll('.card').forEach((card) => {
    card.addEventListener('dragstart', () => { dragId = card.dataset.id; card.classList.add('dragging'); });
    card.addEventListener('dragend', () => card.classList.remove('dragging'));
    card.addEventListener('dragover', (event) => { event.preventDefault(); card.classList.add('drag-over'); });
    card.addEventListener('dragleave', () => card.classList.remove('drag-over'));
    card.addEventListener('drop', async (event) => {
      event.preventDefault();
      card.classList.remove('drag-over');
      if (!dragId || dragId === card.dataset.id) return;
      const cards = [...document.querySelectorAll('.card')];
      const ids = cards.map((c) => c.dataset.id);
      const from = ids.indexOf(dragId);
      const to = ids.indexOf(card.dataset.id);
      ids.splice(to, 0, ids.splice(from, 1)[0]);
      const grid = document.querySelector('#grid');
      ids.forEach((id) => grid.appendChild(document.querySelector(`.card[data-id="${id}"]`)));
      try {
        await fetch('/api/links/reorder', {
          method: 'POST', credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]')?.content || '' },
          body: JSON.stringify({ ids })
        });
      } catch { location.reload(); }
    });
  });
})();
