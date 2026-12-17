export function normalizeHashtags(raw) {
  const fields = String(raw || '').split(/[\s,;]+/);
  const seen = new Set();
  const out = [];
  for (const f of fields) {
    const clean = f.trim().replace(/^#+/, '');
    if (!clean) continue;
    const tok = `#${clean}`;
    const low = tok.toLowerCase();
    if (seen.has(low)) continue;
    seen.add(low);
    out.push(tok);
  }
  return out.join(' ');
}

export function hasBrandTags(project) {
  if (!project) return false;
  return Boolean(
    String(project.brand_name || '').trim()
    || String(project.brand_product || '').trim()
    || String(project.brand_hashtags || '').trim(),
  );
}

export function formatBrandCaption(baseCaption, project) {
  const base = String(baseCaption || '').trim();
  const product = String(project?.brand_product || '').trim();
  const brand = String(project?.brand_name || '').trim();
  const tags = normalizeHashtags(project?.brand_hashtags || '');

  const lines = [];
  if (base) lines.push(base);
  const meta = [];
  if (product) meta.push(`Produk: ${product}`);
  if (brand) meta.push(`Brand: ${brand}`);
  if (meta.length) lines.push(meta.join(' · '));
  if (tags) lines.push(tags);
  return lines.join('\n');
}

export function appendBrandScriptBlock(parts, project) {
  if (!hasBrandTags(project)) return parts;
  const product = String(project?.brand_product || '').trim();
  const brand = String(project?.brand_name || '').trim();
  const tags = normalizeHashtags(project?.brand_hashtags || '');
  parts.push('', 'TAGGING PRODUK & BRAND:');
  if (product) parts.push(`- Produk: ${product}`);
  if (brand) parts.push(`- Brand: ${brand}`);
  if (tags) parts.push(`- Hashtag: ${tags}`);
  return parts;
}
