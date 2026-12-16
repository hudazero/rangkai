import { num } from './format.js';

export async function api(method, path, body, signal) {
  const opt = { method, headers: {}, signal };
  if (body !== undefined) {
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opt);
  } catch {
    throw new Error('Tidak bisa terhubung ke server.');
  }
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    // status dan kode dibawa supaya pemanggil bisa membedakan 404/409,
    // mis. 409 "usulan_menunggu" di panel Asisten.
    const err = new Error(data.error || `Server membalas ${res.status}.`);
    err.status = res.status;
    err.kode = data.kode || '';
    throw err;
  }
  return data;
}

// upload memakai XHR karena fetch belum bisa melaporkan progres upload.
export function upload(projectId, segment, files, onProgress) {
  return new Promise((resolve, reject) => {
    const fd = new FormData();
    for (const f of files) fd.append('files', f, f.name);
    const xhr = new XMLHttpRequest();
    xhr.open('POST', `/api/projects/${projectId}/clips?segment=${segment}`);
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress(e.loaded / e.total);
    };
    xhr.onload = () => {
      let data = {};
      try { data = JSON.parse(xhr.responseText); } catch { /* bukan JSON */ }
      if (xhr.status >= 200 && xhr.status < 300) {
        resolve(data);
        return;
      }
      let msg = data.error || `Upload gagal (${xhr.status}).`;
      if (data.skipped?.length > 1) msg += '\n' + data.skipped.map((f) => `• ${f.reason}`).join('\n');
      reject(new Error(msg));
    };
    xhr.onerror = () => reject(new Error('Koneksi terputus saat upload.'));
    xhr.send(fd);
  });
}

export async function uploadWatermarkLogo(projectId, file) {
  const fd = new FormData();
  fd.append('file', file, file.name || 'watermark.png');
  let res;
  try {
    res = await fetch(`/api/projects/${projectId}/watermark/logo`, { method: 'POST', body: fd });
  } catch {
    throw new Error('Tidak bisa terhubung ke server.');
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.error || `Gagal mengunggah logo (${res.status}).`);
  }
  return data;
}

// checkDisk menanyakan sisa disk server sebelum upload, supaya file besar
// tidak sempat dikirim lalu ditolak. Server tetap memeriksa sendiri.
export async function checkDisk(files) {
  let health;
  try {
    health = await api('GET', '/api/health');
  } catch {
    return null;
  }
  if (!health.min_free_mb || health.disk_free_mb == null) return null;
  const uploadMB = files.reduce((n, f) => n + f.size, 0) / 1024 / 1024;
  if (health.disk_free_mb >= health.min_free_mb + uploadMB) return null;
  return `Ruang disk server tidak cukup: sisa ${num.format(health.disk_free_mb)} MB, upload ini ${num.format(uploadMB)} MB, `
    + `dan minimal ${num.format(health.min_free_mb)} MB harus tetap kosong. Hapus proyek atau hasil render yang tidak dipakai.`;
}
