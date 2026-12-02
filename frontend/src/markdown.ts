import { marked } from 'marked';
import DOMPurify from 'dompurify';
import hljs from 'highlight.js/lib/common';
import markedKatex from 'marked-katex-extension';
import 'katex/dist/katex.min.css';

marked.use({ breaks: true }, markedKatex({ throwOnError: false })); // $…$ and $$…$$; bad TeX shows red instead of throwing

DOMPurify.addHook('afterSanitizeAttributes', (n) => {
  if (n.tagName === 'A') {
    n.setAttribute('target', '_blank');
    n.setAttribute('rel', 'noopener noreferrer');
  }
});

// Sanitized because replies can quote fetched web pages.
export const renderMarkdown = (text: string) => DOMPurify.sanitize(marked.parse(text, { async: false }));

export function highlight(el: HTMLElement | null) {
  el?.querySelectorAll<HTMLElement>('pre code:not([data-highlighted]):not(.language-mermaid)').forEach((c) => hljs.highlightElement(c));
}

let diagrams = 0;

// renderDiagrams draws ```mermaid blocks as diagrams, keeping the source under
// a toggle; a block mermaid can't parse stays as code. Mermaid is large, so it
// loads the first time a reply holds one.
// shortcut: drawn in the theme of the moment; a theme switch shows on the next render.
export async function renderDiagrams(el: HTMLElement | null, dark: boolean) {
  const blocks = el ? [...el.querySelectorAll<HTMLElement>('pre > code.language-mermaid:not([data-diagram])')] : [];
  if (!blocks.length) return;
  blocks.forEach((c) => { c.dataset.diagram = 'pending'; });
  const { default: mermaid } = await import('mermaid');
  // strict: labels stay text, no click handlers or scripts; replies are untrusted.
  mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', suppressErrorRendering: true, theme: dark ? 'dark' : 'default' });
  for (const code of blocks) {
    const pre = code.parentElement;
    if (!pre?.isConnected) continue;
    try {
      const { svg } = await mermaid.render(`diagram-${++diagrams}`, code.textContent ?? '');
      const fig = document.createElement('figure');
      fig.className = 'diagram';
      fig.innerHTML = svg;
      zoomable(fig);
      const source = document.createElement('details');
      source.className = 'diagram-source';
      const summary = document.createElement('summary');
      summary.textContent = 'Mermaid source';
      pre.replaceWith(fig);
      source.append(summary, pre);
      fig.after(source);
      code.dataset.diagram = 'done';
    } catch {
      code.dataset.diagram = 'error';
      hljs.highlightElement(code);
    }
  }
}

// A wide diagram is shrunk to fit; clicking it shows it at full size, scrolling sideways.
function zoomable(fig: HTMLElement) {
  const svg = fig.querySelector('svg');
  if (!svg) return;
  Object.assign(fig, { tabIndex: 0, title: 'Click to zoom' });
  fig.setAttribute('role', 'button');
  fig.setAttribute('aria-label', 'Diagram: zoom in or out');
  const toggle = () => {
    const zoomed = fig.classList.toggle('zoomed');
    svg.style.width = zoomed ? svg.style.maxWidth : '';
    fig.title = zoomed ? 'Click to fit' : 'Click to zoom';
  };
  fig.addEventListener('click', toggle);
  fig.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      toggle();
    }
  });
}
