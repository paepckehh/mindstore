// One shared EventSource per browser: Web Locks elect the leader tab,
// BroadcastChannel fans events out; falls back to one EventSource per tab.
const EVENT_TYPES = ['hello', 'reset', 'node.upsert', 'node.delete', 'space.rename', 'trash.restore', 'trash.purge', 'presence', 'presence.leave'];
const DURABLE = new Set(['node.upsert', 'node.delete', 'space.rename', 'trash.restore', 'trash.purge']);

export function connectRealtime({ space, since = 0, onEvent, onStatus }) {
  const tabId = Math.random().toString(36).slice(2);
  const channelName = 'mindstore-sse-' + space;
  let closed = false;
  let isLeader = false;
  let es = null;
  let retryTimer = null;
  let retryDelay = 1000;
  let bc = null;
  let releaseLock = null;
  let lastSeq = Number(since) || 0;
  let currentStatus = 'connecting';
  const history = [];
  const hasBC = typeof BroadcastChannel !== 'undefined';
  const hasLocks = !!(navigator.locks && navigator.locks.request);

  const setStatus = (st) => {
    if (closed) return;
    currentStatus = st;
    onStatus(st);
  };

  const deliver = (ev) => {
    if (closed) return;
    if (ev.seq && ev.seq > lastSeq) lastSeq = ev.seq;
    onEvent(ev);
  };

  const record = (ev) => {
    if (!DURABLE.has(ev.type)) return;
    history.push(ev);
    if (history.length > 1024) history.shift();
  };

  const openES = () => {
    if (closed || es) return;
    setStatus('connecting');
    const url = `/api/v1/s/${space}/events?since=${encodeURIComponent(lastSeq)}`;
    es = new EventSource(url);
    es.onopen = () => { retryDelay = 1000; setStatus('open'); };
    es.onerror = () => {
      setStatus('offline');
      if (es) { es.close(); es = null; }
      if (!retryTimer && !closed) {
        retryTimer = setTimeout(() => { retryTimer = null; openES(); }, retryDelay);
        retryDelay = Math.min(retryDelay * 2, 30000);
      }
    };
    for (const type of EVENT_TYPES) {
      es.addEventListener(type, (e) => {
        let ev;
        try {
          ev = JSON.parse(e.data);
        } catch {
          return;
        }
        if (!ev || !ev.type) ev = { type, seq: lastSeq, data: null };
        if (type === 'hello') setStatus('open');
        record(ev);
        deliver(ev);
        if (bc && isLeader) {
          try { bc.postMessage({ kind: 'event', event: ev }); } catch { /* ignore */ }
        }
      });
    }
  };

  const becomeLeader = () => {
    if (closed) return;
    isLeader = true;
    openES();
  };

  const requestLeader = () => {
    if (!hasLocks) {
      becomeLeader();
      return;
    }
    navigator.locks.request(channelName, () => {
      if (closed) return Promise.resolve();
      becomeLeader();
      return new Promise((resolve) => {
        releaseLock = resolve;
      });
    }).catch(() => {
      if (!closed) becomeLeader();
    });
  };

  if (hasBC) {
    bc = new BroadcastChannel(channelName);
    bc.onmessage = (msg) => {
      const m = msg.data;
      if (!m || typeof m !== 'object') return;
      if (m.kind === 'event' && !isLeader) {
        deliver(m.event);
      } else if (m.kind === 'status' && !isLeader) {
        setStatus(m.status);
      } else if (m.kind === 'sync' && isLeader) {
        const reqSince = Number(m.since) || 0;
        const oldest = history.length ? history[0].seq : lastSeq;
        if (reqSince < lastSeq && (history.length === 0 || reqSince + 1 < oldest)) {
          try { bc.postMessage({ kind: 'reset', to: m.tabId, seq: lastSeq }); } catch { /* ignore */ }
        } else {
          const events = history.filter((ev) => ev.seq > reqSince);
          try { bc.postMessage({ kind: 'sync-reply', to: m.tabId, events, seq: lastSeq, status: currentStatus }); } catch { /* ignore */ }
        }
      } else if (m.kind === 'sync-reply' && !isLeader && m.to === tabId) {
        for (const ev of m.events || []) deliver(ev);
        if (m.seq > lastSeq) lastSeq = m.seq;
        setStatus(m.status || 'open');
      } else if (m.kind === 'reset' && !isLeader && m.to === tabId) {
        if (m.seq > lastSeq) lastSeq = m.seq;
        deliver({ type: 'reset', seq: lastSeq, data: null });
      }
    };
  }

  if (hasBC && hasLocks) {
    // Ask an existing leader for missed events once we subscribe as follower.
    setTimeout(() => {
      if (!closed && !isLeader && bc) {
        try { bc.postMessage({ kind: 'sync', since, tabId }); } catch { /* ignore */ }
      }
    }, 80);
  }
  requestLeader();

  // Periodic status heartbeat from leader so followers know the connection state.
  const statusTimer = setInterval(() => {
    if (!closed && isLeader && bc) {
      try { bc.postMessage({ kind: 'status', status: currentStatus }); } catch { /* ignore */ }
    }
  }, 5000);

  return {
    seq() { return lastSeq; },
    status() { return currentStatus; },
    close() {
      if (closed) return;
      closed = true;
      if (retryTimer) { clearTimeout(retryTimer); retryTimer = null; }
      clearInterval(statusTimer);
      if (es) { es.close(); es = null; }
      if (releaseLock) { try { releaseLock(); } catch { /* ignore */ } releaseLock = null; }
      if (bc) { try { bc.close(); } catch { /* ignore */ } bc = null; }
    },
  };
}
