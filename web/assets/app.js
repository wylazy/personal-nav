// Progressive enhancement only: every page is server-rendered and works
// through normal links/forms. This script adds keyboard focus, live
// filtering on the home page, delete confirmations, and drag ordering.
(function () {
  if (document.body.dataset.theme === 'system' && matchMedia('(prefers-color-scheme: dark)').matches) {
    document.body.classList.add('dark');
  }

  // Inline handlers would be blocked by the CSP (script-src 'self'),
  // so wire these behaviours here instead.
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

  const grid = document.querySelector('#grid');
  const emptyState = document.querySelector('#emptyState');
  const tabInput = document.querySelector('#activeTab');
  const addressMode = document.querySelector('#addressMode');
  const tabs = [...document.querySelectorAll('.tab[data-tab]')];
  let activeTab = tabInput?.value || 'all';

  function allCards() {
    return [...document.querySelectorAll('.card')];
  }

  function visibleCards() {
    return allCards().filter((card) => !card.hidden);
  }

  function sortCards() {
    if (!grid) return;
    const cards = allCards();
    cards.sort((a, b) => {
      if (activeTab === 'frequent') {
        return Number(b.dataset.pinned || 0) - Number(a.dataset.pinned || 0) ||
          Number(b.dataset.clickCount || 0) - Number(a.dataset.clickCount || 0) ||
          Number(a.dataset.index || 0) - Number(b.dataset.index || 0);
      }
      if (activeTab === 'recent') {
        return Number(b.dataset.lastOpened || 0) - Number(a.dataset.lastOpened || 0) ||
          Number(a.dataset.index || 0) - Number(b.dataset.index || 0);
      }
      return Number(a.dataset.index || 0) - Number(b.dataset.index || 0);
    });
    cards.forEach((card) => grid.appendChild(card));
  }

  function updateAddressMode() {
    const mode = addressMode?.value || 'public';
    allCards().forEach((card) => {
      const link = card.querySelector('.card-link');
      if (link) link.href = `/links/${encodeURIComponent(card.dataset.id)}/open?addressMode=${encodeURIComponent(mode)}`;
      if (!card.dataset.description) {
        const desc = card.querySelector('.desc');
        if (desc) desc.textContent = mode === 'internal' ? card.dataset.internalUrl : card.dataset.publicUrl;
      }
    });
  }

  function applyFilters(updateURL = false) {
    const query = input.value.trim().toLowerCase();
    let visible = 0;
    allCards().forEach((card) => {
      const inTab = activeTab === 'all' || activeTab === 'frequent' ||
        (activeTab === 'recent' ? Number(card.dataset.lastOpened || 0) > 0 : card.dataset.category === activeTab);
      const matches = !query || (card.dataset.search || '').includes(query);
      card.hidden = !(inTab && matches);
      card.draggable = activeTab === 'all' && !query;
      if (!card.hidden) visible++;
    });
    if (emptyState) emptyState.hidden = visible !== 0;
    tabs.forEach((tab) => tab.classList.toggle('active', tab.dataset.tab === activeTab));
    if (tabInput) tabInput.value = activeTab;
    sortCards();
    updateAddressMode();
    if (updateURL) {
      const params = new URLSearchParams();
      if (activeTab !== 'all') params.set('tab', activeTab);
      if (addressMode?.value) params.set('addressMode', addressMode.value);
      if (input.value.trim()) params.set('q', input.value.trim());
      history.pushState(null, '', params.toString() ? `/?${params}` : '/');
    }
  }

  // The home page contains every link once, so category switching is
  // local and does not wait for another server round trip.
  tabs.forEach((tab) => {
    tab.addEventListener('click', (event) => {
      event.preventDefault();
      activeTab = tab.dataset.tab || 'all';
      applyFilters(true);
    });
  });
  addressMode?.addEventListener('change', () => applyFilters(true));
  input.addEventListener('input', () => applyFilters());
  addEventListener('popstate', () => {
    const params = new URLSearchParams(location.search);
    activeTab = params.get('tab') || 'all';
    if (addressMode && params.get('addressMode')) addressMode.value = params.get('addressMode');
    input.value = params.get('q') || '';
    applyFilters();
  });
  applyFilters();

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
