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


  const bulkForm = document.querySelector('#bulkForm');
  if (bulkForm) {
    const rows = [...document.querySelectorAll('.bulk-row')];
    const checks = [...document.querySelectorAll('.bulk-check')];
    const count = document.querySelector('#bulkSelectedCount');
    const selectAll = document.querySelector('#bulkSelectAll');
    const search = document.querySelector('#bulkSearch');
    const category = document.querySelector('#bulkCategoryFilter');
    const updateCount = () => {
      count.textContent = `已选 ${checks.filter((c) => c.checked).length} 个`;
      if (selectAll) {
        const visibleChecks = rows.filter((row) => !row.hidden).map((row) => row.querySelector('.bulk-check'));
        const checkedVisible = visibleChecks.filter((c) => c.checked).length;
        selectAll.checked = visibleChecks.length > 0 && checkedVisible === visibleChecks.length;
        selectAll.indeterminate = checkedVisible > 0 && checkedVisible < visibleChecks.length;
      }
    };
    const applyBulkFilter = () => {
      const q = (search?.value || '').trim().toLowerCase();
      const wantedCategory = category?.value === '__uncategorized__' ? '' : category?.value;
      let visible = 0;
      rows.forEach((row) => {
        row.hidden = Boolean((q && !(row.dataset.search || '').includes(q)) ||
          (category?.value && row.dataset.category !== wantedCategory));
        // A row filtered out of view must not stay selected: the form
        // would otherwise submit (and e.g. delete) links the user can
        // no longer see.
        if (row.hidden) row.querySelector('.bulk-check').checked = false;
        else visible++;
      });
      const empty = document.querySelector('#bulkEmpty');
      if (empty) empty.hidden = visible !== 0;
      updateCount();
    };
    checks.forEach((check) => check.addEventListener('change', updateCount));
    selectAll?.addEventListener('change', () => {
      rows.filter((row) => !row.hidden).forEach((row) => { row.querySelector('.bulk-check').checked = selectAll.checked; });
      updateCount();
    });
    search?.addEventListener('input', applyBulkFilter);
    category?.addEventListener('change', applyBulkFilter);
    // Filtering is local; the GET form remains only as a no-JS fallback.
    document.querySelector('#bulkFilter')?.addEventListener('submit', (event) => {
      event.preventDefault();
      applyBulkFilter();
    });
    bulkForm.addEventListener('submit', (event) => {
      const selected = checks.filter((c) => c.checked).length;
      if (!selected) { event.preventDefault(); alert('请先选择至少一个链接'); return; }
      if (document.querySelector('#bulkAction')?.value === 'delete' && !confirm(`删除选中的 ${selected} 个链接？修改前状态会自动备份。`)) event.preventDefault();
    });
    applyBulkFilter(); updateCount();
  }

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
  const tabs = [...document.querySelectorAll('.tab[data-tab]')];
  let activeTab = tabInput?.value || 'all';

  function allCards() {
    return [...document.querySelectorAll('.card')];
  }

  function visibleCards() {
    return allCards().filter((card) => !card.hidden);
  }

  let selectedCard = null;
  function setSelected(card, scroll = false) {
    allCards().forEach((item) => item.classList.toggle('keyboard-selected', item === card));
    selectedCard = card || null;
    if (scroll && selectedCard) selectedCard.scrollIntoView({ block: 'nearest' });
  }
  function moveSelection(direction) {
    const cards = visibleCards();
    if (!cards.length) return;
    let index = cards.indexOf(selectedCard);
    if (index < 0) index = 0;
    else if (direction === 'left') index = Math.max(0, index - 1);
    else if (direction === 'right') index = Math.min(cards.length - 1, index + 1);
    else {
      const current = cards[index];
      const rows = [...new Set(cards.map((card) => card.offsetTop))].sort((a, b) => a - b);
      const rowIndex = rows.indexOf(current.offsetTop) + (direction === 'down' ? 1 : -1);
      if (rowIndex < 0 || rowIndex >= rows.length) return;
      const candidates = cards.filter((card) => card.offsetTop === rows[rowIndex]);
      const target = candidates.reduce((best, card) =>
        Math.abs(card.offsetLeft - current.offsetLeft) < Math.abs(best.offsetLeft - current.offsetLeft) ? card : best);
      index = cards.indexOf(target);
    }
    setSelected(cards[index], true);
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
    if (!selectedCard || selectedCard.hidden) setSelected(visibleCards()[0] || null);
    tabs.forEach((tab) => tab.classList.toggle('active', tab.dataset.tab === activeTab));
    if (tabInput) tabInput.value = activeTab;
    sortCards();
    if (updateURL) {
      const params = new URLSearchParams();
      if (activeTab !== 'all') params.set('tab', activeTab);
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
  input.addEventListener('input', () => applyFilters());
  addEventListener('popstate', () => {
    const params = new URLSearchParams(location.search);
    activeTab = params.get('tab') || 'all';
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
    const target = selectedCard && !selectedCard.hidden ? selectedCard : visibleCards()[0];
    if (target && input.value.trim()) {
      event.preventDefault();
      target.querySelector('.card-link')?.click();
    }
  });

  addEventListener('keydown', (event) => {
    const target = event.target;
    const typing = target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement ||
      target instanceof HTMLSelectElement || target?.isContentEditable;
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
      event.preventDefault(); input.focus(); input.select(); return;
    }
    if (event.altKey && /^[1-9]$/.test(event.key)) {
      const card = visibleCards()[Number(event.key) - 1];
      if (card) { event.preventDefault(); setSelected(card, true); card.querySelector('.card-link')?.click(); }
      return;
    }
    const arrows = { ArrowLeft: 'left', ArrowRight: 'right', ArrowUp: 'up', ArrowDown: 'down' };
    if (arrows[event.key] && (!typing || target === input)) {
      event.preventDefault(); moveSelection(arrows[event.key]); return;
    }
    if (event.key === 'Escape' && target === input) {
      input.value = ''; applyFilters(true); input.blur(); return;
    }
    if (typing || event.ctrlKey || event.metaKey || event.altKey) return;
    const key = event.key.toLowerCase();
    const vim = { h: 'left', l: 'right', k: 'up', j: 'down' };
    if (vim[key]) { event.preventDefault(); moveSelection(vim[key]); }
    else if (event.key === 'Enter' && selectedCard) { event.preventDefault(); selectedCard.querySelector('.card-link')?.click(); }
    else if (event.key === '/' ) { event.preventDefault(); input.focus(); input.select(); }
    else if (event.key === '?') { const help = document.querySelector('#shortcutHelp'); if (help) help.open = !help.open; }
    else if (key === 'n') location.href = '/links/new';
    else if (key === 'e' && selectedCard) location.href = `/links/${selectedCard.dataset.id}/edit`;
    else if (event.key === '[' || event.key === ']') {
      const index = tabs.findIndex((tab) => tab.dataset.tab === activeTab);
      const next = tabs[(index + (event.key === ']' ? 1 : -1) + tabs.length) % tabs.length];
      if (next) { activeTab = next.dataset.tab; applyFilters(true); }
    }
  });

  async function refreshHealth() {
    if (!document.querySelector('[data-health-for]')) return;
    try {
      const resp = await fetch('/api/health-statuses', { credentials: 'same-origin' });
      if (!resp.ok) return;
      const data = await resp.json();
      (data.statuses || []).forEach((item) => {
        const el = document.querySelector(`[data-health-for="${item.id}"]`);
        if (!el) return;
        el.className = `health health-${item.status || 'unknown'}`;
        el.title = item.error || '服务状态';
        const text = el.querySelector('.health-text');
        if (text) {
          text.textContent = item.status === 'online'
            ? `在线 · ${item.latencyMs || 0} ms`
            : item.status === 'offline'
              ? `离线${item.statusCode ? ` · HTTP ${item.statusCode}` : ''}`
              : '等待检测';
        }
      });
    } catch { /* keep last rendered status */ }
  }
  refreshHealth();
  setInterval(refreshHealth, 30000);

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
