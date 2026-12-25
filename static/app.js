// Small helpers around htmx: closing, arrow keys, zoom, print and slide show.
(() => {
  const $ = (s, e = document) => e.querySelector(s);
  const viewer = () => $('#viewer .viewer');
  let timer = 0, opener = 0, arrivals = null;

  function close() {
    stopShow();
    $('#viewer').replaceChildren();
    document.body.classList.remove('looking');
    // Put her back on the photo she was looking at.
    const tile = $(`.tile[data-id="${opener}"]`);
    if (tile) { tile.scrollIntoView({ block: 'nearest' }); tile.focus({ preventScroll: true }); }
  }

  function step(dir) {
    const b = $(`#viewer .${dir}`);
    if (b) b.click();
    return !!b;
  }

  function startShow() {
    document.body.classList.add('slideshow');
    nextSlide();
  }
  function stopShow() {
    clearTimeout(timer);
    document.body.classList.remove('slideshow');
  }
  function nextSlide() {
    clearTimeout(timer);
    if (!document.body.classList.contains('slideshow')) return;
    const video = $('#viewer video');
    if (video) {
      const go = () => { if (document.body.classList.contains('slideshow') && !step('next')) stopShow(); };
      video.onended = go;
      video.onerror = go;
      video.play().catch(go);
      return;
    }
    timer = setTimeout(() => { if (!step('next')) stopShow(); }, 6000);
  }

  const canOpenFull = () => !!$('#where')?.dataset.here;

  function zoom() {
    const frame = $('.frame'), img = $('.photo'), button = $('[data-zoom]');
    if (!img) return;
    const on = frame.classList.toggle('zoomed');
    if (button) button.textContent = on ? 'Make it smaller' : 'Make it bigger';
    if (!on) return;
    const middle = () => frame.scrollTo((frame.scrollWidth - frame.clientWidth) / 2, (frame.scrollHeight - frame.clientHeight) / 2);
    middle();
    useFull(img).then(middle);
  }

  // Only a small picture is kept on the computer. Swap in the real photo when
  // its stick (or the computer, or the family server) has it.
  function useFull(img) {
    if (!img || !canOpenFull() || img.dataset.isFull) return Promise.resolve();
    return new Promise(done => {
      const big = new Image();
      big.onload = () => { img.src = big.src; img.dataset.isFull = 1; img.classList.remove('small'); done(); };
      big.onerror = () => done();
      big.src = img.dataset.full;
    });
  }

  document.addEventListener('click', e => {
    if (document.body.classList.contains('slideshow') && e.isTrusted) { stopShow(); e.preventDefault(); e.stopPropagation(); return; }
    const t = e.target.closest('[data-close],[data-zoom],[data-print],[data-printpage],[data-slideshow],.photo');
    if (!t) return;
    if (t.matches('[data-close]')) close();
    else if (t.matches('[data-print]')) useFull($('.photo')).then(() => setTimeout(() => window.print(), 100));
    else if (t.matches('[data-printpage]')) window.print();
    else if (t.matches('[data-slideshow]')) { document.body.classList.add('slideshow'); $('.tile')?.click(); }
    else if (!dragged) zoom();
  }, true);

  // Drag a zoomed photo around.
  let drag = null, dragged = false;
  document.addEventListener('pointerdown', e => {
    dragged = false;
    const frame = e.target.closest('.frame.zoomed');
    if (frame) drag = { frame, x: e.clientX, y: e.clientY, l: frame.scrollLeft, t: frame.scrollTop };
  });
  document.addEventListener('pointermove', e => {
    if (!drag) return;
    if (Math.hypot(e.clientX - drag.x, e.clientY - drag.y) > 6) dragged = true;
    drag.frame.scrollTo(drag.l - e.clientX + drag.x, drag.t - e.clientY + drag.y);
  });
  document.addEventListener('pointerup', () => { drag = null; });

  document.addEventListener('keydown', e => {
    if (!viewer()) return;
    if (document.body.classList.contains('slideshow')) { stopShow(); e.preventDefault(); return; }
    if (e.target.matches('input,textarea,video')) { if (e.key === 'Escape') e.target.blur(); return; }
    if (e.key === 'Escape') close();
    else if (e.key === 'ArrowLeft') step('prev');
    else if (e.key === 'ArrowRight') step('next');
  });

  document.addEventListener('submit', e => {
    const ask = e.target.dataset.confirm;
    if (ask && !confirm(ask)) e.preventDefault();
  }, true);

  document.addEventListener('htmx:afterSwap', e => {
    if (e.target.id === 'viewer' && viewer()) {
      opener = viewer().dataset.id;
      document.body.classList.add('looking');
      viewer().focus();
      nextSlide();
    }
  });

  document.addEventListener('htmx:beforeRequest', e => {
    if (e.target.id === 'q') window.scrollTo(0, 0);
  });

  let looked = null;
  document.addEventListener('htmx:afterSettle', () => {
    // The "where is it" card is replaced when a stick comes or goes: try again then.
    const img = $('#viewer .photo'), where = $('#where');
    if (img && !img.dataset.isFull && canOpenFull() && looked !== where) {
      looked = where;
      // Not while she's flicking past.
      setTimeout(() => { if (img.isConnected) useFull(img); }, 120);
    }
    const s = $('#status');
    if (!s || !s.dataset.arrivals) return;
    const before = arrivals;
    arrivals = s.dataset.arrivals;
    // New photos were found: show them, unless that would disturb her.
    if (before !== null && before !== arrivals && $('#results') && !viewer() && window.scrollY < 300) {
      htmx.ajax('GET', '/photos?q=' + encodeURIComponent($('#q').value), '#results');
    }
  });
})();
