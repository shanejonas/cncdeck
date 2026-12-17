// Live authenticated MJPEG stream client and draggable Picture-in-Picture overlay.

const STORAGE_SIZE_KEY = 'cncdeck.cameraPipSize';
const STORAGE_POS_KEY = 'cncdeck.cameraPipPos';
const SIZES = ['sm', 'md', 'lg'];
const SIZE_LABELS = { sm: 'Size: S', md: 'Size: M', lg: 'Size: L' };
const SIZE_NAMES = { sm: 'Small', md: 'Medium', lg: 'Large' };
const VIEWPORT_MARGIN = 12;
const STALL_AFTER_MS = 4500;

function sentenceCaseText(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  return s[0].toUpperCase() + s.slice(1);
}

function loadStoredSize() {
  try {
    const raw = window.localStorage.getItem(STORAGE_SIZE_KEY);
    if (SIZES.includes(raw)) return raw;
  } catch {
    // Ignore storage errors in restricted contexts.
  }
  return window.innerWidth <= 1100 ? 'sm' : 'md';
}

function saveStoredSize(size) {
  try {
    window.localStorage.setItem(STORAGE_SIZE_KEY, size);
  } catch {
    // Ignore storage errors.
  }
}

function loadStoredPos() {
  try {
    const raw = window.localStorage.getItem(STORAGE_POS_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    if (parsed && Number.isFinite(parsed.left) && Number.isFinite(parsed.top)) {
      return { left: parsed.left, top: parsed.top };
    }
  } catch {
    // Ignore invalid stored coordinates.
  }
  return null;
}

function saveStoredPos(pos) {
  try {
    if (!pos) window.localStorage.removeItem(STORAGE_POS_KEY);
    else window.localStorage.setItem(STORAGE_POS_KEY, JSON.stringify(pos));
  } catch {
    // Ignore storage errors.
  }
}

function findSequence(buf, seq, start = 0) {
  const limit = buf.length - seq.length;
  outer: for (let i = start; i <= limit; i++) {
    for (let j = 0; j < seq.length; j++) {
      if (buf[i + j] !== seq[j]) continue outer;
    }
    return i;
  }
  return -1;
}

const CRLFCRLF = new Uint8Array([13, 10, 13, 10]);
const HEADER_DECODER = new TextDecoder('ascii');

function concatBytes(a, b) {
  if (!a || a.length === 0) return b;
  if (!b || b.length === 0) return a;
  const out = new Uint8Array(a.length + b.length);
  out.set(a, 0);
  out.set(b, a.length);
  return out;
}

/**
 * Streams authenticated multipart/x-mixed-replace JPEG frames from /camera/stream.
 * Returns a handle with stop().
 */
export function startMJPEGStream(url, headersFn, { onFrame, onStatus, onError, onUnauthorized } = {}) {
  let stopped = false;
  let controller = null;
  let reconnectTimer = null;
  let backoffMs = 800;

  async function pump() {
    while (!stopped) {
      controller = new AbortController();
      onStatus?.('connecting');
      let lastErrorMsg = '';
      try {
        const res = await fetch(url, {
          headers: typeof headersFn === 'function' ? headersFn() : {},
          credentials: 'omit',
          cache: 'no-store',
          signal: controller.signal,
        });
        if (!res.ok) {
          let detail = `Camera stream unavailable (${res.status})`;
          try {
            const j = await res.json();
            if (j?.error) detail = j.error;
          } catch {
            // Keep HTTP status message.
          }
          detail = sentenceCaseText(detail);
          if (res.status === 401) {
            onError?.(detail, res.status);
            onUnauthorized?.();
            return;
          }
          if (res.status === 403 || res.status === 404) {
            onError?.(detail, res.status);
            return;
          }
          lastErrorMsg = detail;
          onError?.(detail, res.status);
        } else if (!res.body) {
          lastErrorMsg = 'Browser does not support streaming camera responses';
          onError?.(lastErrorMsg);
          return;
        } else {
          backoffMs = 800;
          const reader = res.body.getReader();
          let buf = new Uint8Array(0);
          let expectedLen = -1;

          while (!stopped) {
            const { value, done } = await reader.read();
            if (done) break;
            if (!value || value.length === 0) continue;
            buf = concatBytes(buf, value);

            while (!stopped) {
              if (expectedLen < 0) {
                const headerEnd = findSequence(buf, CRLFCRLF, 0);
                if (headerEnd < 0) {
                  if (buf.length > 64 * 1024) {
                    buf = buf.subarray(buf.length - 4096);
                  }
                  break;
                }
                const headerText = HEADER_DECODER.decode(buf.subarray(0, headerEnd));
                buf = buf.subarray(headerEnd + 4);
                const match = /content-length:\s*(\d+)/i.exec(headerText);
                if (!match) {
                  continue;
                }
                const parsed = Number.parseInt(match[1], 10);
                if (!Number.isFinite(parsed) || parsed <= 0 || parsed > 10 * 1024 * 1024) {
                  continue;
                }
                expectedLen = parsed;
              }

              if (buf.length < expectedLen) {
                break;
              }
              const frameBytes = buf.slice(0, expectedLen);
              buf = buf.subarray(expectedLen);
              expectedLen = -1;
              if (buf.length >= 2 && buf[0] === 13 && buf[1] === 10) {
                buf = buf.subarray(2);
              }
              onFrame?.(frameBytes);
            }
          }
          try {
            reader.releaseLock();
          } catch {
            // Ignore lock release errors on abort.
          }
        }
      } catch (err) {
        if (stopped || err?.name === 'AbortError') return;
        lastErrorMsg = sentenceCaseText(err?.message || 'Camera stream interrupted');
        onError?.(lastErrorMsg);
      }

      if (stopped) return;
      onStatus?.('reconnecting', lastErrorMsg);
      await new Promise(resolve => {
        reconnectTimer = setTimeout(() => {
          reconnectTimer = null;
          resolve();
        }, backoffMs);
      });
      backoffMs = Math.min(4000, Math.round(backoffMs * 1.6));
    }
  }

  pump();

  return {
    stop() {
      stopped = true;
      if (reconnectTimer) {
        clearTimeout(reconnectTimer);
        reconnectTimer = null;
      }
      if (controller) {
        try {
          controller.abort();
        } catch {
          // Ignore abort errors.
        }
        controller = null;
      }
    },
  };
}

/**
 * Manages the floating, opt-in, draggable Picture-in-Picture webcam overlay.
 */
export function createCameraPiPController({
  container,
  headEl,
  canvas,
  statusEl,
  fpsEl,
  hudEl,
  sizeBtn,
  toggleBtn,
  headersFn,
  getHudText,
  onUnauthorized,
  onOpenChange,
}) {
  let available = false;
  let open = false;
  let size = loadStoredSize();
  let customPos = loadStoredPos();
  let streamHandle = null;
  let health = 'idle'; // idle | connecting | live | reconnecting | stalled | error
  let decoding = false;
  let pendingFrame = null;
  let frameTimes = [];
  let lastFrameAt = 0;
  let hasDrawnFrame = false;
  let freshnessTimer = null;
  let dragState = null;

  const ctx = canvas ? canvas.getContext('2d', { alpha: false }) : null;

  function applyHealthClasses() {
    const isLive = open && health === 'live';
    const isWarn = open && (health === 'connecting' || health === 'reconnecting');
    const isErr = open && (health === 'error' || health === 'stalled');
    if (container) {
      container.classList.toggle('is-stream-live', isLive);
      container.classList.toggle('is-stream-warn', isWarn);
      container.classList.toggle('is-stream-error', isErr);
    }
    if (toggleBtn) {
      toggleBtn.classList.toggle('is-live', open && available && !isErr);
      toggleBtn.classList.toggle('is-stream-live', isLive && available);
      toggleBtn.classList.toggle('is-stream-warn', isWarn && available);
      toggleBtn.classList.toggle('is-stream-error', isErr && available);
    }
  }

  function setHealth(nextHealth) {
    health = nextHealth;
    applyHealthClasses();
  }

  function applySizeClass() {
    if (!container) return;
    for (const s of SIZES) {
      container.classList.toggle(`size-${s}`, s === size);
    }
    if (sizeBtn) {
      sizeBtn.textContent = SIZE_LABELS[size] || 'Size: M';
      sizeBtn.title = `Camera size: ${SIZE_NAMES[size] || 'Medium'} (click to resize)`;
      sizeBtn.setAttribute('aria-label', `Cycle camera size, currently ${SIZE_NAMES[size] || 'Medium'}`);
    }
  }

  function estimatedWidth() {
    const tablet = window.innerWidth <= 1100;
    if (size === 'lg') return tablet ? 440 : 560;
    if (size === 'sm') return tablet ? 272 : 280;
    return tablet ? 304 : 400;
  }

  function applyPosition(clampOnly = false) {
    if (!container) return;
    if (!customPos) {
      if (!clampOnly) {
        container.style.left = '';
        container.style.top = '';
        container.style.right = '';
        container.style.bottom = '';
      }
      return;
    }
    const rect = container.getBoundingClientRect();
    const width = rect.width || Math.min(estimatedWidth(), window.innerWidth - VIEWPORT_MARGIN * 2);
    const height = rect.height || Math.round((width * 9) / 16) + 46;
    const maxLeft = Math.max(VIEWPORT_MARGIN, window.innerWidth - width - VIEWPORT_MARGIN);
    const maxTop = Math.max(VIEWPORT_MARGIN, window.innerHeight - height - VIEWPORT_MARGIN);
    const clampedLeft = Math.min(maxLeft, Math.max(VIEWPORT_MARGIN, Math.round(customPos.left)));
    const clampedTop = Math.min(maxTop, Math.max(VIEWPORT_MARGIN, Math.round(customPos.top)));
    customPos = { left: clampedLeft, top: clampedTop };
    container.style.left = `${clampedLeft}px`;
    container.style.top = `${clampedTop}px`;
    container.style.right = 'auto';
    container.style.bottom = 'auto';
  }

  function syncToggleButton() {
    if (!toggleBtn) return;
    toggleBtn.hidden = !available;
    toggleBtn.setAttribute('aria-pressed', open ? 'true' : 'false');
    toggleBtn.title = open
      ? 'Hide live shop camera picture-in-picture overlay'
      : 'Show live shop camera picture-in-picture overlay across all tabs';
    applyHealthClasses();
  }

  function setStatusText(text, { isError = false, compactBanner = false } = {}) {
    if (!statusEl) return;
    if (!text) {
      statusEl.hidden = true;
      statusEl.textContent = '';
      statusEl.classList.remove('is-error', 'is-banner');
      statusEl.setAttribute('role', 'status');
      return;
    }
    statusEl.hidden = false;
    statusEl.textContent = text;
    statusEl.classList.toggle('is-error', isError);
    statusEl.classList.toggle('is-banner', compactBanner);
    statusEl.setAttribute('role', isError ? 'alert' : 'status');
  }

  function updateFPSReadout() {
    if (!fpsEl) return;
    const now = performance.now();
    const cutoff = now - 2000;
    while (frameTimes.length && frameTimes[0] < cutoff) {
      frameTimes.shift();
    }
    if (frameTimes.length < 2) {
      fpsEl.textContent = hasDrawnFrame ? 'Live' : 'Connecting…';
      return;
    }
    const spanSec = (frameTimes[frameTimes.length - 1] - frameTimes[0]) / 1000;
    const fps = spanSec > 0.1 ? Math.round((frameTimes.length - 1) / spanSec) : 0;
    fpsEl.textContent = fps > 0 ? `${fps} fps` : 'Live';
  }

  function updateHud() {
    if (!hudEl || typeof getHudText !== 'function') return;
    const text = getHudText();
    if (!text) {
      hudEl.hidden = true;
      hudEl.textContent = '';
      return;
    }
    hudEl.hidden = false;
    hudEl.textContent = text;
  }

  function stopFreshnessTimer() {
    if (freshnessTimer) {
      clearInterval(freshnessTimer);
      freshnessTimer = null;
    }
  }

  function startFreshnessTimer() {
    stopFreshnessTimer();
    freshnessTimer = setInterval(() => {
      if (!open || !streamHandle || !hasDrawnFrame || !lastFrameAt) return;
      if (performance.now() - lastFrameAt > STALL_AFTER_MS && health === 'live') {
        setHealth('stalled');
        if (fpsEl) fpsEl.textContent = 'Stalled';
        setStatusText('Camera stream stalled — waiting for frames…', { isError: true, compactBanner: true });
      }
    }, 2000);
  }

  async function renderFrame(jpegBytes) {
    if (!canvas || !ctx || !open) return;
    if (decoding) {
      // Keep only the newest unread frame so display latency stays minimal.
      pendingFrame = jpegBytes;
      return;
    }
    decoding = true;
    let current = jpegBytes;
    try {
      while (current && open) {
        pendingFrame = null;
        const blob = new Blob([current], { type: 'image/jpeg' });
        if (typeof createImageBitmap === 'function') {
          const bitmap = await createImageBitmap(blob);
          try {
            if (!open) break;
            const targetW = Math.min(1280, bitmap.width || 640);
            const targetH = bitmap.width
              ? Math.max(1, Math.round((targetW * bitmap.height) / bitmap.width))
              : 360;
            if (canvas.width !== targetW || canvas.height !== targetH) {
              canvas.width = targetW;
              canvas.height = targetH;
            }
            ctx.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
          } finally {
            bitmap.close();
          }
        } else {
          const url = URL.createObjectURL(blob);
          try {
            await new Promise((resolve, reject) => {
              const img = new Image();
              img.onload = () => {
                if (open) {
                  canvas.width = Math.min(1280, img.naturalWidth || 640);
                  canvas.height = Math.min(720, img.naturalHeight || 360);
                  ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
                }
                resolve();
              };
              img.onerror = reject;
              img.src = url;
            });
          } finally {
            URL.revokeObjectURL(url);
          }
        }
        hasDrawnFrame = true;
        lastFrameAt = performance.now();
        frameTimes.push(lastFrameAt);
        setHealth('live');
        setStatusText('');
        updateFPSReadout();
        current = pendingFrame;
      }
    } catch {
      // Ignore single corrupted frame decode error; next frame recovers automatically.
    } finally {
      decoding = false;
    }
  }

  function stopStream() {
    stopFreshnessTimer();
    if (streamHandle) {
      streamHandle.stop();
      streamHandle = null;
    }
    pendingFrame = null;
    frameTimes = [];
    lastFrameAt = 0;
    if (!open) setHealth('idle');
  }

  function syncStream() {
    const shouldStream = open && available && !document.hidden;
    if (!shouldStream) {
      stopStream();
      return;
    }
    if (streamHandle) return;
    hasDrawnFrame = false;
    lastFrameAt = 0;
    setHealth('connecting');
    setStatusText('Connecting to live camera…');
    if (fpsEl) fpsEl.textContent = 'Connecting…';
    startFreshnessTimer();
    streamHandle = startMJPEGStream('/camera/stream?fps=15', headersFn, {
      onFrame: renderFrame,
      onUnauthorized() {
        setOpen(false);
        onUnauthorized?.();
      },
      onStatus(status, detail) {
        if (status === 'connecting') {
          if (!hasDrawnFrame) {
            setHealth('connecting');
            if (!statusEl?.classList.contains('is-error')) {
              setStatusText('Connecting to live camera…');
            }
          }
        } else if (status === 'reconnecting') {
          setHealth(detail ? 'error' : 'reconnecting');
          if (fpsEl) fpsEl.textContent = 'Reconnecting…';
          const msg = detail ? `${detail} — reconnecting…` : 'Stream interrupted — reconnecting…';
          setStatusText(msg, { isError: !!detail, compactBanner: hasDrawnFrame });
        }
      },
      onError(msg, statusCode) {
        setHealth('error');
        if (fpsEl) fpsEl.textContent = 'Offline';
        const clean = sentenceCaseText(msg || 'Camera stream unavailable');
        setStatusText(clean, {
          isError: true,
          compactBanner: hasDrawnFrame && statusCode !== 404,
        });
      },
    });
  }

  function setOpen(nextOpen) {
    const target = !!(nextOpen && available);
    if (open === target) {
      syncToggleButton();
      return;
    }
    const shouldRestoreFocus = !target && !!(container && container.contains(document.activeElement));
    open = target;
    if (open) {
      applySizeClass();
      applyPosition(false);
      updateHud();
    }
    if (container) {
      container.hidden = !open;
      container.classList.toggle('is-open', open);
    }
    syncToggleButton();
    if (open) {
      requestAnimationFrame(() => applyPosition(true));
      syncStream();
    } else {
      stopStream();
      if (shouldRestoreFocus) toggleBtn?.focus();
    }
    onOpenChange?.(open);
  }

  function toggle() {
    setOpen(!open);
  }

  function cycleSize() {
    const idx = SIZES.indexOf(size);
    size = SIZES[(idx + 1) % SIZES.length];
    saveStoredSize(size);
    applySizeClass();
    requestAnimationFrame(() => applyPosition(true));
  }

  function resetPosition() {
    customPos = null;
    saveStoredPos(null);
    applyPosition(false);
  }

  function setAvailable(nextAvailable) {
    const normalized = !!nextAvailable;
    if (available === normalized) {
      syncToggleButton();
      return;
    }
    available = normalized;
    if (!available && open) {
      setOpen(false);
    }
    syncToggleButton();
  }

  if (container) {
    container.addEventListener('pointerdown', e => {
      if (!e.target.closest('button')) {
        try {
          container.focus({ preventScroll: true });
        } catch {
          // Ignore focus errors.
        }
      }
    });
  }

  // Drag support via Pointer Events (mouse + shop tablet touch).
  if (headEl && container) {
    headEl.addEventListener('pointerdown', e => {
      if (e.button !== 0 && e.pointerType === 'mouse') return;
      if (e.target.closest('button')) return;
      const rect = container.getBoundingClientRect();
      dragState = {
        pointerId: e.pointerId,
        offsetX: e.clientX - rect.left,
        offsetY: e.clientY - rect.top,
      };
      container.classList.add('is-dragging');
      try {
        headEl.setPointerCapture(e.pointerId);
      } catch {
        // Ignore capture failure on synthetic events.
      }
      e.preventDefault();
    });

    headEl.addEventListener('pointermove', e => {
      if (!dragState || e.pointerId !== dragState.pointerId) return;
      customPos = {
        left: e.clientX - dragState.offsetX,
        top: e.clientY - dragState.offsetY,
      };
      applyPosition(false);
    });

    const endDrag = e => {
      if (!dragState || e.pointerId !== dragState.pointerId) return;
      dragState = null;
      container.classList.remove('is-dragging');
      if (customPos) saveStoredPos(customPos);
      try {
        headEl.releasePointerCapture(e.pointerId);
      } catch {
        // Ignore if not captured.
      }
    };
    headEl.addEventListener('pointerup', endDrag);
    headEl.addEventListener('pointercancel', endDrag);
    headEl.addEventListener('dblclick', e => {
      if (e.target.closest('button')) return;
      resetPosition();
    });
  }

  document.addEventListener('keydown', e => {
    if (e.key !== 'Escape' || !open) return;
    if (document.querySelector('dialog[open]')) return;
    const active = document.activeElement;
    if (active && ['INPUT', 'TEXTAREA', 'SELECT'].includes(active.tagName)) return;
    setOpen(false);
    toggleBtn?.focus();
  });

  document.addEventListener('visibilitychange', () => {
    syncStream();
  });
  window.addEventListener('resize', () => {
    if (open) applyPosition(true);
  });
  window.addEventListener('pagehide', () => {
    stopStream();
  });

  applySizeClass();
  syncToggleButton();

  return {
    setAvailable,
    setOpen,
    toggle,
    cycleSize,
    resetPosition,
    updateHud,
    isOpen: () => open,
  };
}
