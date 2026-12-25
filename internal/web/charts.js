(() => {
  'use strict';

  const dayMinutes = 24 * 60;
  const slotCount = 3;
  const paletteStorageKey = 'stand-reminder-charts-palette';
  const colors = new Map();
  const tooltipData = new WeakMap();
  let paletteDay;
  let revision = 0;
  let lastSnapshot;
  let hoveredMark;
  let shownMark;
  let hideTimer;
  let labelObserver;

  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function pad2(value) {
    return String(value).padStart(2, '0');
  }

  function localDay() {
    const date = new Date();
    return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
  }

  function dateOffset(days) {
    const date = new Date();
    date.setDate(date.getDate() + days);
    return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
  }

  // Date ranges map the sidebar/statistics period to the RPC query params the
  // Go side accepts: today is one day, 7d is the trailing week (from = today-6),
  // 30d is the trailing 30 days. The API treats from/to as an inclusive local
  // date range and fills missing days with zeros.
  function dateRangeFor(range) {
    const today = localDay();
    if (range === '7d') return { from: dateOffset(-6), to: today };
    if (range === '30d') return { from: dateOffset(-29), to: today };
    return { from: today, to: today };
  }

  function queryFor(range) {
    const { from, to } = dateRangeFor(range);
    return `date=${encodeURIComponent(from)}&range=${encodeURIComponent(range)}`;
  }

  // Reserve each day's slots on first sight. Rank changes and partial refreshes
  // leave those reservations alone. The neutral slot can represent several apps.
  function reserveColors(keys) {
    const day = localDay();
    if (paletteDay !== day) {
      paletteDay = day;
      colors.clear();
      try {
        const saved = JSON.parse(window.localStorage.getItem(paletteStorageKey));
        if (saved?.day === day && Array.isArray(saved.keys)) {
          saved.keys.slice(0, slotCount).forEach((key, slot) => {
            if (typeof key === 'string' && key && !colors.has(key)) colors.set(key, slot);
          });
        }
      } catch {
        // The in-memory mapping also works when storage is unavailable.
      }
    }

    const used = new Set(colors.values());
    let changed = false;
    for (const key of keys) {
      if (!key || colors.has(key)) continue;
      let slot = 0;
      while (used.has(slot)) slot++;
      if (slot === slotCount) break;
      colors.set(key, slot);
      used.add(slot);
      changed = true;
    }
    if (!changed) return;

    const slots = Array(slotCount).fill(null);
    for (const [key, slot] of colors) slots[slot] = key;
    try {
      window.localStorage.setItem(paletteStorageKey, JSON.stringify({ day, keys: slots }));
    } catch {
      // Keep using the current mapping without persistence.
    }
  }

  function seriesOf(key) {
    return colors.get(key) ?? 'other';
  }

  function formatSeconds(total) {
    if (!total) return '<1m';
    if (total < 60) return '<1m';
    const minutes = Math.round(total / 60);
    const hours = Math.floor(minutes / 60);
    const remainder = minutes % 60;
    if (!hours) return `${remainder}m`;
    return remainder ? `${hours}h ${String(remainder).padStart(2, '0')}m` : `${hours}h`;
  }

  function exactSeconds(total) {
    const seconds = Math.max(0, Number(total || 0));
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    return `${hours ? `${hours}h ` : ''}${hours || minutes ? `${minutes}m ` : ''}${seconds % 60}s`;
  }

  async function refreshAppUsage() {
    const list = document.getElementById('appUsageList');
    const track = document.getElementById('appTimeline');
    if (!list || !track) return;

    const request = ++revision;
    const panel = list.closest('#appUsagePanel');
    panel.setAttribute('aria-busy', 'true');
    try {
      const read = async (path) => {
        const data = await window.controlCenterRequest(path);
        if (!Array.isArray(data)) throw new Error('Expected chart data array');
        return data;
      };
      const range = typeof currentRange === 'string' ? currentRange : 'today';
      const { from, to } = dateRangeFor(range);
      const params = `from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`;
      // The timeline is a single-day visual; for multi-day ranges show the
      // most recent day (to) while the ranking aggregates the whole range.
      const [usage, events] = await Promise.all([
        read(`/api/app-usage?${params}`),
        read(`/api/app-timeline?date=${encodeURIComponent(to)}`),
      ]);
      if (request !== revision) return;

      const snapshot = JSON.stringify([range, localDay(), document.documentElement.lang, usage, events]);
      if (snapshot !== lastSnapshot) {
        reserveColors([...usage, ...events].map((entry) => entry.app_key));
        renderRankedList(list, usage);
        renderTimeline(track, events, usage);
        lastSnapshot = snapshot;
      }
      panel.querySelector('.charts-load-error')?.remove();
    } catch {
      if (request !== revision) return;
      let message = panel.querySelector('.charts-load-error');
      if (!message) {
        message = element('p', 'charts-load-error');
        message.setAttribute('role', 'status');
        panel.querySelector('.timeline-wrap').before(message);
      }
      message.textContent = t('chartsLoadFailed');
    } finally {
      if (request === revision) panel.removeAttribute('aria-busy');
    }
  }

  function renderRankedList(list, usage) {
    reserveColors(usage.map((app) => app.app_key));
    const focused = list.contains(document.activeElement) ? document.activeElement : null;
    const rows = [];
    const marks = [];
    const maxSeconds = usage.reduce((max, app) => Math.max(max, app.foreground_seconds), 0);
    const items = usage.map((app) => {
      const name = app.name || app.app_key;
      const { foreground_seconds: foreground, interactive_seconds: interactive, passive_seconds: passive } = app;
      const detail = `${t('appInteractive')} ${exactSeconds(interactive)} · ${t('appPassive')} ${exactSeconds(passive)}`;
      const item = element('li', 'ranked-row');
      const button = element('button', 'charts-rank-button');
      button.dataset.chartKey = app.app_key;
      const dot = element('span', 'app-dot charts-ink');
      const barTrack = element('span', 'bar-track');
      const bar = element('span', 'bar charts-ink');
      dot.setAttribute('aria-hidden', 'true');
      barTrack.setAttribute('aria-hidden', 'true');
      bar.style.width = `${maxSeconds ? (foreground / maxSeconds) * 100 : 0}%`;
      barTrack.append(bar);
      button.append(dot, element('span', 'app-name', name), barTrack,
        element('span', 'duration', formatSeconds(foreground)), element('span', 'detail', detail));
      bindMark(button, seriesOf(app.app_key), name, exactSeconds(foreground), detail);
      button.onpointerenter = () => hoverMark(button);
      button.onpointerleave = leaveMark;
      marks.push(button);
      item.append(button);
      rows.push([name, exactSeconds(foreground), exactSeconds(interactive), exactSeconds(passive), app.sessions ?? 0]);
      return item;
    });
    if (shownMark) hideTip();
    list.replaceChildren(...(items.length ? items : [element('li', 'charts-empty', t('appUsageEmpty'))]));
    const summary = renderTable(list, 'usage', 'appRanking',
      ['chartsApplication', 'chartsForeground', 'appInteractive', 'appPassive', 'appSessions'], rows);
    if (focused) restoreFocus(focused, marks, summary);
  }

  function parseHM(value) {
    if (typeof value !== 'string' || !/^(?:(?:[01][0-9]|2[0-3]):[0-5][0-9]|24:00)$/.test(value)) return NaN;
    const [hours, minutes] = value.split(':').map(Number);
    return hours * 60 + minutes;
  }

  function formatHM(minutes) {
    return `${String(Math.floor(minutes / 60)).padStart(2, '0')}:${String(minutes % 60).padStart(2, '0')}`;
  }

  function typeLabel(type) {
    switch (type) {
      case 'foreground_interactive': return t('timelineInteractive');
      case 'foreground_passive': return t('timelinePassive');
      case 'foreground_idle': return t('statsIdle');
      case 'background_media': return t('chartsBackgroundMedia');
      case 'background_running': return t('chartsBackgroundRunning');
      default: return type || '—';
    }
  }

  function renderTimeline(track, events, usage) {
    const axis = document.getElementById('appTimelineAxis');
    const legend = document.getElementById('timelineLegend');
    if (!axis || !legend) return;

    reserveColors([...usage, ...events].map((entry) => entry.app_key));
    const names = new Map(usage.map((app) => [app.app_key, app.name || app.app_key]));
    const focused = track.contains(document.activeElement) ? document.activeElement : null;
    const blocks = [];
    for (const entry of events) {
      const start = parseHM(entry.start);
      const rawEnd = parseHM(entry.end);
      // The store splits sessions at midnight but formats that endpoint as 00:00.
      const end = rawEnd === 0 && start > 0 ? dayMinutes : rawEnd;
      if (!Number.isFinite(start) || !Number.isFinite(end) || start >= dayMinutes || end < start) continue;
      const appKey = entry.app_key;
      blocks.push({ appKey, name: names.get(appKey) || entry.name || appKey, start, end, type: entry.type });
    }
    // The backend already merges adjacent sessions of the same activity type.
    blocks.sort((a, b) => a.start - b.start);

    const entriesByApp = new Map(blocks.map(({ appKey, name }) => [appKey, name]));
    const groups = new Map();
    for (const [key, name] of entriesByApp) {
      const series = seriesOf(key);
      groups.set(series, groups.has(series) ? t('chartsOther') : name);
    }
    const candidates = new Map();
    const rows = [];
    const marks = blocks.map((block, index) => {
      const { appKey, name, start, end, type } = block;
      const series = seriesOf(appKey);
      const mark = element('button', type === 'foreground_passive' ? 'seg audio' : 'seg');
      mark.dataset.chartKey = JSON.stringify([appKey, start, type]);
      mark.dataset.chartIndex = index;
      mark.tabIndex = index === 0 ? 0 : -1;
      mark.style.left = `${(start / dayMinutes) * 100}%`;
      mark.style.width = `${((end - start) / dayMinutes) * 100}%`;
      const duration = formatSeconds((end - start) * 60 || 1);
      const activity = typeLabel(type);
      const range = `${formatHM(start)}–${formatHM(end)}`;
      const detail = `${range} · ${activity}`;
      bindMark(mark, series, name, duration, detail);
      mark.setAttribute('aria-label', `${name} · ${duration} · ${detail}`);
      if (groups.size <= 4 && groups.get(series) === name && end - start > (candidates.get(series)?.length ?? 0)) {
        candidates.set(series, { mark, name, length: end - start });
      }
      rows.push([name, formatHM(start), formatHM(end), duration, activity]);
      return mark;
    });
    for (const { mark, name } of candidates.values()) {
      const label = element('span', 'charts-segment-label', name);
      label.setAttribute('aria-hidden', 'true');
      mark.append(label);
    }

    if (shownMark) hideTip();
    track.classList.toggle('empty', !marks.length);
    track.setAttribute('role', 'group');
    track.setAttribute('aria-label', t('timelineTitle'));
    if (marks.length > 1) track.setAttribute('aria-description', t('chartsTimelineKeyboard'));
    else track.removeAttribute('aria-description');
    track.replaceChildren(...(marks.length ? marks : [element('span', 'caption', t('timelineEmpty'))]));
    axis.replaceChildren(...(marks.length ? [0, 3, 6, 9, 12, 15, 18, 21, 24].map((hour) => {
      const tick = element('span', '', String(hour).padStart(2, '0'));
      tick.style.left = `${(hour / 24) * 100}%`;
      return tick;
    }) : []));
    axis.setAttribute('aria-hidden', 'true');
    legend.replaceChildren(...[...groups].map(([series, name]) => {
      const item = element('li');
      item.dataset.chartSeries = series;
      if (entriesByApp.size > 1) item.append(element('span', 'dot charts-ink'));
      item.append(element('span', 'legend-name', name));
      return item;
    }));
    bindTimeline(track, blocks, marks);
    if (typeof ResizeObserver !== 'undefined') {
      labelObserver ??= new ResizeObserver((entries) => entries.forEach(({ target }) => fitLabels(target)));
      labelObserver.observe(track);
    }
    fitLabels(track);
    const summary = renderTable(track, 'timeline', 'timelineTitle',
      ['chartsApplication', 'chartsStart', 'chartsEnd', 'chartsDuration', 'chartsActivityType'], rows, 'chartsTimelinePrecision');
    if (focused) restoreFocus(focused, marks, summary);
  }

  function fitLabels(track) {
    for (const label of track.querySelectorAll('.charts-segment-label')) {
      label.classList.toggle('fits', label.parentElement.clientWidth >= label.offsetWidth + 10);
    }
  }

  function renderTable(anchor, sectionName, title, columns, rows, note) {
    const panel = anchor.closest('#appUsagePanel');
    let details = panel.querySelector('.charts-data');
    if (!details) {
      details = element('details', 'charts-data card');
      details.append(element('summary'));
      panel.querySelector('#appUsageList').closest('.card').after(details);
    }
    const summary = details.firstElementChild;
    summary.textContent = t('chartsViewData');
    const tableSlot = `charts-data-${sectionName}`;
    let section = details.querySelector(`.${tableSlot}`);
    if (!section) {
      section = element('div', tableSlot);
      details.append(section);
    }
    section.hidden = !rows.length;
    details.hidden = !details.querySelector('div:not([hidden])');
    section.replaceChildren();
    if (!rows.length) return summary;

    const table = element('table');
    table.createCaption().textContent = t(title);
    const headers = table.createTHead().insertRow();
    for (const key of columns) {
      const header = element('th', '', t(key));
      header.scope = 'col';
      headers.append(header);
    }
    const body = table.createTBody();
    for (const [label, ...values] of rows) {
      const row = body.insertRow();
      const header = element('th', '', label);
      header.scope = 'row';
      row.append(header);
      for (const value of values) row.insertCell().textContent = value;
    }
    section.append(table);
    if (note) section.append(element('p', 'charts-table-note', t(note)));
    return summary;
  }

  function restoreFocus(previous, marks, summary) {
    const mark = marks.find((node) => node.dataset.chartKey === previous.dataset.chartKey)
      || marks[Math.min(Number(previous.dataset.chartIndex ?? 0), marks.length - 1)];
    if (mark) mark.focus({ preventScroll: true });
    else if (!summary.parentElement.hidden) summary.focus({ preventScroll: true });
  }

  function bindTimeline(track, blocks, marks) {
    // Select the closest interval in a 24px-wide pointer target even when the
    // painted segment is only a pixel. Actual painted targets take priority.
    function findMark(event) {
      const hit = event.target.closest('.seg');
      if (hit) return hit;
      const rect = track.getBoundingClientRect();
      const minute = ((event.clientX - rect.left) / rect.width) * dayMinutes;
      let closest;
      let distance = (12 / rect.width) * dayMinutes;
      for (let index = 0; index < blocks.length; index++) {
        const { start, end } = blocks[index];
        const gap = Math.max(start - minute, minute - end, 0);
        if (gap < distance) {
          closest = marks[index];
          distance = gap;
        }
      }
      return closest;
    }
    track.onpointermove = (event) => {
      if (event.pointerType !== 'touch') hoverMark(findMark(event));
    };
    track.onpointerleave = leaveMark;
    track.onpointerup = (event) => {
      if (event.pointerType === 'touch') findMark(event)?.focus({ preventScroll: true });
    };
    track.onfocusin = (event) => {
      if (!marks.includes(event.target)) return;
      track.querySelector('.seg[tabindex="0"]')?.setAttribute('tabindex', '-1');
      event.target.tabIndex = 0;
    };
    track.onkeydown = (event) => {
      const index = Number(event.target.dataset.chartIndex);
      if (!Number.isInteger(index) || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const destination = { ArrowLeft: index - 1, ArrowRight: index + 1, Home: 0, End: marks.length - 1 }[event.key];
      if (!Number.isInteger(destination)) return;
      event.preventDefault();
      marks[Math.max(0, Math.min(marks.length - 1, destination))].focus({ preventScroll: true });
    };
  }

  function bindMark(mark, series, name, duration, detail) {
    mark.type = 'button';
    mark.dataset.chartSeries = series;
    tooltipData.set(mark, { name, duration, detail });
    mark.onfocus = mark.onclick = () => showMark(mark);
    mark.onblur = () => {
      if (shownMark === mark && hoveredMark !== mark) hideTip();
    };
  }

  function hoverMark(mark) {
    if (!mark) {
      if (hoveredMark) leaveMark();
      return;
    }
    if (hoveredMark === mark) return;
    hoveredMark = mark;
    showMark(mark);
  }

  function leaveMark() {
    hoveredMark = null;
    window.clearTimeout(hideTimer);
    hideTimer = window.setTimeout(() => {
      const focused = document.activeElement;
      if (tooltipData.has(focused)) showMark(focused);
      else hideTip();
    }, 180);
  }

  function showMark(mark) {
    showTip(tooltipData.get(mark), null, mark);
  }

  function showTip(block, color, seg) {
    const tip = document.getElementById('timelineTip');
    if (!tip) return;
    window.clearTimeout(hideTimer);
    shownMark?.removeAttribute('data-chart-active');
    shownMark = seg;
    seg.dataset.chartActive = '';
    tip.dataset.chartSeries = seg.dataset.chartSeries ?? 'other';
    const dot = document.getElementById('tipDot');
    dot.style.background = color || '';
    dot.setAttribute('aria-hidden', 'true');
    document.getElementById('tipName').textContent = block.name;
    document.getElementById('tipDur').textContent = block.duration ?? formatSeconds(block.covered * 60);
    document.getElementById('tipSub').textContent = block.detail ?? `${formatHM(block.start)}–${formatHM(block.end)} · ${typeLabel(block.type)}`;
    tip.setAttribute('role', 'tooltip');
    tip.onpointerenter = () => window.clearTimeout(hideTimer);
    tip.onpointerleave = leaveMark;
    tip.hidden = false;

    const panelRect = tip.offsetParent?.getBoundingClientRect();
    if (!panelRect) return;
    const markRect = seg.getBoundingClientRect();
    const width = tip.offsetWidth;
    const height = tip.offsetHeight;
    const minLeft = Math.max(8, 8 - panelRect.left);
    const maxLeft = Math.min(panelRect.right, document.documentElement.clientWidth) - panelRect.left - width - 8;
    const center = markRect.left - panelRect.left + (markRect.width - width) / 2;
    const top = markRect.top >= height + 8 ? markRect.top - height - 4 : markRect.bottom + 4;
    tip.style.left = `${Math.max(minLeft, Math.min(maxLeft, center))}px`;
    tip.style.top = `${top - panelRect.top}px`;
  }

  function hideTip() {
    const tip = document.getElementById('timelineTip');
    if (tip) tip.hidden = true;
    window.clearTimeout(hideTimer);
    hoveredMark = null;
    shownMark?.removeAttribute('data-chart-active');
    shownMark = null;
  }

  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape' && shownMark) {
      hideTip();
      event.preventDefault();
    }
  });

  // Primary usage view (data-page="stats"): usage totals, daily trend chart
  // and app ranking for the selected inclusive date range. Data comes from
  // /api/app-usage?from&to and /api/app-usage/daily?from&to; the 7d/30d
  // ranges span trailing windows and always include zero days from the API.
  // ---------------------------------------------------------------------
  let usageRevision = 0;
  let lastUsageSnapshot = '';

  function rangeQuery(range) {
    const { from, to } = dateRangeFor(range);
    return `from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`;
  }

  function shortDate(day) {
    if (typeof day !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(day)) return day || '';
    const [y, m, d] = day.split('-').map(Number);
    return `${pad2(m)}-${pad2(d)}`;
  }

  function renderUsageSummary(usage) {
    const totals = usage.reduce((acc, app) => {
      acc.foreground += Number(app.foreground_seconds) || 0;
      acc.interactive += Number(app.interactive_seconds) || 0;
      acc.passive += Number(app.passive_seconds) || 0;
      return acc;
    }, { foreground: 0, interactive: 0, passive: 0 });
    const set = (id, value) => {
      const node = document.getElementById(id);
      if (node) node.textContent = value;
    };
    set('usageTotalValue', totals.foreground ? exactSeconds(totals.foreground) : '—');
    set('usageInteractiveValue', totals.interactive ? exactSeconds(totals.interactive) : '—');
    set('usagePassiveValue', totals.passive ? exactSeconds(totals.passive) : '—');
    set('usageAppsValue', usage.length ? String(usage.length) : '0');
  }

  function renderUsageDaily(series) {
    const root = document.getElementById('usageDailyChart');
    if (!root) return;
    const rows = (Array.isArray(series) ? series : []).map((day) => ({
      date: day.date,
      foreground: Number(day.foreground_seconds) || 0,
      interactive: Number(day.interactive_seconds) || 0,
      passive: Number(day.passive_seconds) || 0,
      sessions: Number(day.sessions) || 0,
    }));
    const max = rows.reduce((m, r) => Math.max(m, r.foreground), 0);
    if (!rows.length || max <= 0) {
      root.replaceChildren(element('p', 'charts-empty', t('usageDailyEmpty')));
      return;
    }
    const wrap = element('div', 'usage-daily-bars');
    wrap.setAttribute('role', 'list');
    for (const row of rows) {
      const column = element('div', 'usage-day');
      column.setAttribute('role', 'listitem');
      column.title = `${row.date} · ${exactSeconds(row.foreground)}`;
      const stack = element('div', 'usage-day-stack');
      const height = row.foreground / max * 100;
      stack.style.height = `${Math.max(row.foreground > 0 ? 2 : 0, height)}%`;
      const interactive = element('span', 'usage-day-seg interactive');
      interactive.style.flexGrow = String(Math.max(0, row.interactive));
      const passive = element('span', 'usage-day-seg passive');
      passive.style.flexGrow = String(Math.max(0, row.passive));
      stack.append(passive, interactive);
      const value = element('span', 'usage-day-value', row.foreground ? formatSeconds(row.foreground) : '');
      const label = element('span', 'usage-day-label', shortDate(row.date));
      column.append(value, stack, label);
      column.setAttribute('aria-label', `${row.date} · ${exactSeconds(row.foreground)}`);
      wrap.append(column);
    }
    const legend = element('div', 'usage-daily-legend');
    const interactiveKey = element('span', 'usage-key interactive');
    interactiveKey.append(t('timelineInteractive'));
    const passiveKey = element('span', 'usage-key passive');
    passiveKey.append(t('timelinePassive'));
    legend.append(interactiveKey, passiveKey);
    root.replaceChildren(wrap, legend);
  }

  let selectedUsageApp = '';

  function renderUsageRanking(list, usage) {
    if (!list) return;
    const max = usage.reduce((m, app) => Math.max(m, Number(app.foreground_seconds) || 0), 0);
    if (!usage.length) {
      list.replaceChildren(element('li', 'charts-empty', t('appUsageEmpty')));
      return;
    }
    const items = usage.slice(0, 12).map((app, index) => {
      const name = app.name || app.app_key;
      const foreground = Number(app.foreground_seconds) || 0;
      const item = element('li', 'usage-rank-row');
      const button = element('button', 'usage-rank-button');
      button.type = 'button';
      button.dataset.appKey = app.app_key;
      button.setAttribute('aria-pressed', String(app.app_key === selectedUsageApp));
      const bar = element('span', 'usage-rank-bar');
      const fill = element('span', 'usage-rank-fill');
      fill.style.width = `${max ? (foreground / max) * 100 : 0}%`;
      fill.dataset.series = `s${index % 3}`;
      bar.append(fill);
      const meta = element('span', 'usage-rank-meta');
      meta.append(
        element('span', 'usage-rank-name', name),
        element('span', 'usage-rank-detail',
          `${t('appInteractive')} ${exactSeconds(app.interactive_seconds || 0)} · ${t('appPassive')} ${exactSeconds(app.passive_seconds || 0)}`),
      );
      button.append(meta, bar, element('span', 'usage-rank-duration', exactSeconds(foreground)));
      button.onclick = () => {
        selectedUsageApp = selectedUsageApp === app.app_key ? '' : app.app_key;
        for (const row of list.querySelectorAll('.usage-rank-button')) {
          row.setAttribute('aria-pressed', String(row.dataset.appKey === selectedUsageApp));
        }
        window.refreshAppSessions?.();
      };
      item.append(button);
      return item;
    });
    list.replaceChildren(...items);
  }

  async function refreshAppSessions() {
    const card = document.getElementById('appDetailCard');
    const list = document.getElementById('appSessionList');
    const caption = document.getElementById('appDetailCaption');
    if (!card || !list) return;
    if (!selectedUsageApp) {
      card.hidden = true;
      list.replaceChildren();
      return;
    }
    card.hidden = false;
    if (caption) caption.textContent = selectedUsageApp;
    const range = typeof currentRange === 'string' && currentRange ? currentRange : 'today';
    const { from, to } = dateRangeFor(range);
    try {
      const data = await window.controlCenterRequest(
        `/api/app-sessions?app_key=${encodeURIComponent(selectedUsageApp)}&from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}&limit=100`);
      if (!Array.isArray(data) || !selectedUsageApp) return;
      if (!data.length) {
        list.replaceChildren(element('li', 'charts-empty', t('appSessionsEmpty')));
        return;
      }
      const locale = document.documentElement.lang || 'zh-CN';
      const fmt = (iso) => {
        const d = new Date(iso);
        return Number.isFinite(d.getTime())
          ? d.toLocaleTimeString(locale, { hour: '2-digit', minute: '2-digit' })
          : String(iso || '');
      };
      const items = data.map((row) => {
        const li = element('li', 'app-session-row');
        const time = element('span', 'app-session-time', `${fmt(row.start)} – ${fmt(row.end)}`);
        const dur = element('span', 'app-session-duration', exactSeconds(row.seconds || 0));
        const type = element('span', 'app-session-type',
          row.type === 'foreground_passive' ? t('timelinePassive') : t('timelineInteractive'));
        li.append(time, dur, type);
        return li;
      });
      list.replaceChildren(...items);
    } catch {
      list.replaceChildren(element('li', 'charts-empty', t('appSessionsLoadFailed')));
    }
  }

  async function refreshUsageView() {
    const panel = document.getElementById('usageRankingList');
    if (!panel) return;
    const request = ++usageRevision;
    const range = typeof currentRange === 'string' && currentRange ? currentRange : 'today';
    const query = rangeQuery(range);
    try {
      const read = async (path) => {
        const data = await window.controlCenterRequest(path);
        if (!Array.isArray(data)) throw new Error('Expected array');
        return data;
      };
      const [usage, series] = await Promise.all([
        read(`/api/app-usage?${query}`),
        read(`/api/app-usage/daily?${query}`),
      ]);
      if (request !== usageRevision) return;
      const snapshot = JSON.stringify([range, document.documentElement.lang, usage, series]);
      if (snapshot === lastUsageSnapshot) return;
      lastUsageSnapshot = snapshot;
      if (selectedUsageApp && !usage.some((app) => app.app_key === selectedUsageApp)) selectedUsageApp = '';
      renderUsageSummary(usage);
      renderUsageDaily(series);
      renderUsageRanking(panel, usage);
      window.refreshAppSessions?.();
    } catch {
      if (request !== usageRevision) return;
      const root = document.getElementById('usageDailyChart');
      if (root) root.replaceChildren(element('p', 'charts-empty', t('chartsLoadFailed')));
      panel.replaceChildren(element('li', 'charts-empty', t('chartsLoadFailed')));
    }
  }

  Object.assign(window, { formatSeconds, refreshAppUsage, refreshUsageView, refreshAppSessions, renderRankedList, renderTimeline, showTip, hideTip, dateRangeFor, dateOffset, queryFor, rangeQuery });
})();

