export interface SyntaxToken { text: string; style?: string }

export const H = {
  key: "color:var(--lh-key)",
  null_: "color:var(--lh-null);font-style:italic",
  bool: "color:var(--lh-bool)",
  num: "color:var(--lh-num)",
  punct: "color:var(--lh-punct)",
  str: "color:var(--lh-str-json)",
};

const PUNCT_CHARS = new Set([":", ";", ",", "{", "}", "[", "]", "(", ")", '"', "'", "`", "=", "<", ">", "&", "|", "/", "\\", "+", "-", "*"]);
const TERM_RE = /(?:(?:(?:"(?:[^"\\]|\\.)*")|[^\s:=]+)\s*[:=]\s*(?:(?:"(?:[^"\\]|\\.)*")|\S+))|(?:"(?:[^"\\]|\\.)*")|\S+/g;

export const isJSONContentType = (ct: string) => {
  const n = ct.toLowerCase();
  return n.includes("/json") || n.includes("+json");
};

export const escapeHTML = (value: string) => value.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");

export const splitFilterTerms = (pattern: string) =>
  pattern.trim() ? (pattern.match(TERM_RE)?.map((s) => s.trim()).filter(Boolean) ?? []) : [];

export function formatFilterTerm(text: string): string {
  const t = text.trim();
  if (!t) return "";
  if (t.length >= 2 && ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'")))) return t;
  if (/[:=]/.test(t)) return t;
  return /\s/.test(t) ? `"${t.replace(/"/g, '\\"')}"` : t;
}

function compileTermRegexSource(term: string): string | null {
  const p = term.trim();
  if (!p) return null;
  const quoted = p.startsWith('"') && p.endsWith('"') && p.length >= 2 && !p.slice(1, -1).includes('"');
  const rawTokens = (quoted ? p.slice(1, -1) : p).split(/(\s+)/);
  const body = rawTokens
    .map((tok, i) => {
      if (/^\s+$/.test(tok)) {
        const prev = rawTokens[i - 1] ?? "";
        const next = rawTokens[i + 1] ?? "";
        return (prev && PUNCT_CHARS.has(prev.at(-1)!)) || (next && PUNCT_CHARS.has(next[0])) ? "\\s*" : "\\s+";
      }
      return tok.replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replace(/([:=,])/g, "\\s*$1\\s*");
    })
    .join("");
  return quoted ? `"?${body}"?` : body;
}

export function buildFlexiblePatternRegex(pattern: string): RegExp | null {
  const sources = splitFilterTerms(pattern).map(compileTermRegexSource).filter((s): s is string => Boolean(s));
  if (!sources.length) return null;
  try {
    return new RegExp(sources.length === 1 ? sources[0] : `(?:${sources.join("|")})`, "gi");
  } catch {
    return null;
  }
}

export function highlightSearchText(text: string, pattern?: string): string {
  const rx = pattern?.trim() ? buildFlexiblePatternRegex(pattern) : null;
  if (!rx) return escapeHTML(text);
  let out = "";
  let last = 0;
  for (let m: RegExpExecArray | null; (m = rx.exec(text)) !== null; ) {
    if (m.index > last) out += escapeHTML(text.slice(last, m.index));
    out += `<mark class="log-search-match">${escapeHTML(m[0])}</mark>`;
    last = m.index + m[0].length;
    if (!m[0].length) rx.lastIndex++;
  }
  return last < text.length ? out + escapeHTML(text.slice(last)) : out;
}

const renderPlainTokens = (tokens: SyntaxToken[]) =>
  tokens.map((t) => (!t.text ? "" : t.style ? `<span style="${t.style}">${escapeHTML(t.text)}</span>` : escapeHTML(t.text))).join("");

export function renderTokensWithHighlight(tokens: SyntaxToken[], pattern?: string): string {
  const rx = pattern?.trim() ? buildFlexiblePatternRegex(pattern) : null;
  if (!rx) return renderPlainTokens(tokens);
  const fullLine = tokens.map((t) => t.text).join("");
  const ranges: [number, number][] = [];
  for (let m: RegExpExecArray | null; (m = rx.exec(fullLine)) !== null; ) {
    ranges.push([m.index, m.index + m[0].length]);
    if (!m[0].length) rx.lastIndex++;
  }
  if (!ranges.length) return renderPlainTokens(tokens);

  let out = "";
  let pos = 0;
  for (const token of tokens) {
    if (!token.text) continue;
    const start = pos;
    const end = (pos += token.text.length);
    let html = "";
    let offset = 0;
    for (const [mStart, mEnd] of ranges) {
      if (mEnd <= start || mStart >= end) continue;
      const s = Math.max(0, mStart - start);
      const e = Math.min(token.text.length, mEnd - start);
      if (s > offset) html += escapeHTML(token.text.slice(offset, s));
      html += `<mark class="log-search-match">${escapeHTML(token.text.slice(s, e))}</mark>`;
      offset = e;
    }
    if (offset < token.text.length) html += escapeHTML(token.text.slice(offset));
    out += token.style ? `<span style="${token.style}">${html}</span>` : html;
  }
  return out;
}

function tokenizeJSONValue(raw: string, tokens: SyntaxToken[]) {
  const hasComma = raw.endsWith(",");
  const v = hasComma ? raw.slice(0, -1) : raw;
  const style =
    v === "null" ? H.null_
    : v === "true" || v === "false" ? H.bool
    : /^-?\d+(\.\d+)?([Ee][+-]?\d+)?$/.test(v) ? H.num
    : v === "{" || v === "[" ? H.punct
    : v.startsWith('"') && v.endsWith('"') ? H.str
    : undefined;
  tokens.push(style ? { text: v, style } : { text: v });
  if (hasComma) tokens.push({ text: ",", style: H.punct });
}

function tokenizeJSONLine(line: string): SyntaxToken[] {
  const [, indent = "", content = ""] = line.match(/^(\s*)([\s\S]*)$/) ?? [];
  const tokens: SyntaxToken[] = indent ? [{ text: indent }] : [];
  if (!content) return tokens;
  if (/^[{}\[\]],?$/.test(content)) return [...tokens, { text: content, style: H.punct }];
  const kv = content.match(/^("(?:[^"\\]|\\.)*")(\s*:\s*)([\s\S]*)$/);
  if (kv) {
    tokens.push({ text: kv[1], style: H.key }, { text: kv[2], style: H.punct });
    tokenizeJSONValue(kv[3], tokens);
    return tokens;
  }
  tokenizeJSONValue(content, tokens);
  return tokens;
}

export const highlightJSON = (text: string, searchPattern?: string) =>
  text.split("\n").map((line) => renderTokensWithHighlight(tokenizeJSONLine(line), searchPattern)).join("\n");

export function formatJSONForViewer(value: string, searchPattern?: string): { formatted: string; formattedHtml: string } | null {
  const trimmed = value.trim();
  if (!trimmed) return null;
  try {
    const formatted = JSON.stringify(JSON.parse(trimmed), null, 2);
    return { formatted, formattedHtml: highlightJSON(formatted, searchPattern) };
  } catch {
    return null;
  }
}
