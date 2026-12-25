// Sanitizing markdown renderer: raw HTML is escaped, only allowlisted markup is emitted.
export function escapeHtml(str) {
  return String(str)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function safeUrl(raw, forImage = false) {
  let url = raw.trim().replaceAll('&amp;', '&');
  if (!url) return '';
  if (/^(javascript|data|vbscript|file):/i.test(url)) {
    if (!(forImage && /^data:image\/(png|jpeg|gif|webp);base64,/i.test(url))) return '';
  }
  if (forImage) {
    if (url.startsWith('/api/') || url.startsWith('/assets/')) return url;
    if (/^data:image\/(png|jpeg|gif|webp);base64,/i.test(url)) return url;
    return '';
  }
  if (/^https?:\/\//i.test(url) || /^mailto:/i.test(url)) return url;
  if (url.startsWith('/') && !url.startsWith('//') && !url.includes('\\')) return url;
  return '';
}

function inlineFormat(escaped) {
  let s = escaped;
  const codes = [];
  s = s.replace(/`([^`]+)`/g, (_, c) => {
    codes.push(c);
    return `\u0000C${codes.length - 1}\u0000`;
  });
  s = s.replace(/!\[([^\]]*)\]\(((?:[^()\s]|\([^()]*\))+)\)/g, (m, alt, url) => {
    const u = safeUrl(url, true);
    if (!u) return alt || '';
    return `<img src="${escapeHtml(u)}" alt="${alt}" loading="lazy">`;
  });
  s = s.replace(/\[([^\]]+)\]\(((?:[^()\s]|\([^()]*\))+)\)/g, (m, label, url) => {
    const u = safeUrl(url, false);
    if (!u) return label;
    const ext = /^https?:\/\//i.test(u) ? ' target="_blank" rel="noopener noreferrer"' : '';
    return `<a href="${escapeHtml(u)}"${ext}>${label}</a>`;
  });
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/__([^_]+)__/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^*])\*([^*\n]+)\*/g, '$1<em>$2</em>');
  s = s.replace(/~~([^~]+)~~/g, '<del>$1</del>');
  s = s.replace(/\u0000C(\d+)\u0000/g, (_, i) => `<code>${codes[Number(i)]}</code>`);
  return s;
}

export function renderMarkdown(src) {
  const text = String(src ?? '').replaceAll('\r\n', '\n').replaceAll('\r', '\n');
  const lines = text.split('\n');
  const out = [];
  let i = 0;
  let listType = '';
  const closeList = () => {
    if (listType) {
      out.push(`</${listType}>`);
      listType = '';
    }
  };
  while (i < lines.length) {
    const line = lines[i];
    if (/^```/.test(line)) {
      closeList();
      const buf = [];
      i++;
      while (i < lines.length && !/^```/.test(lines[i])) {
        buf.push(lines[i]);
        i++;
      }
      i++;
      out.push(`<pre><code>${escapeHtml(buf.join('\n'))}</code></pre>`);
      continue;
    }
    if (/^\s*$/.test(line)) {
      closeList();
      i++;
      continue;
    }
    const h = /^(#{1,6})\s+(.*)$/.exec(line);
    if (h) {
      closeList();
      const lvl = Math.min(h[1].length, 3);
      out.push(`<h${lvl}>${inlineFormat(escapeHtml(h[2]))}</h${lvl}>`);
      i++;
      continue;
    }
    if (/^\s*(---|\*\*\*)\s*$/.test(line)) {
      closeList();
      out.push('<hr>');
      i++;
      continue;
    }
    const bq = /^>\s?(.*)$/.exec(line);
    if (bq) {
      closeList();
      const buf = [];
      while (i < lines.length) {
        const m = /^>\s?(.*)$/.exec(lines[i]);
        if (!m) break;
        buf.push(m[1]);
        i++;
      }
      out.push(`<blockquote>${renderMarkdown(buf.join('\n'))}</blockquote>`);
      continue;
    }
    const ul = /^\s*[-*+]\s+(.*)$/.exec(line);
    if (ul) {
      if (listType !== 'ul') {
        closeList();
        out.push('<ul>');
        listType = 'ul';
      }
      out.push(`<li>${inlineFormat(escapeHtml(ul[1]))}</li>`);
      i++;
      continue;
    }
    const ol = /^\s*\d+[.)]\s+(.*)$/.exec(line);
    if (ol) {
      if (listType !== 'ol') {
        closeList();
        out.push('<ol>');
        listType = 'ol';
      }
      out.push(`<li>${inlineFormat(escapeHtml(ol[1]))}</li>`);
      i++;
      continue;
    }
    closeList();
    const buf = [];
    while (i < lines.length && !/^\s*$/.test(lines[i]) && !/^(#{1,6}\s|```|>\s?|\s*[-*+]\s|\s*\d+[.)]\s|\s*(---|\*\*\*)\s*$)/.test(lines[i])) {
      buf.push(lines[i]);
      i++;
    }
    out.push(`<p>${inlineFormat(escapeHtml(buf.join('\n'))).replaceAll('\n', '<br>')}</p>`);
  }
  closeList();
  return out.join('\n');
}
