// 通行密钥(Passkey / WebAuthn):浏览器这一头。管理员页绑定、登录页登录共用。
// 服务端给的参数里二进制都是不带填充的 base64url,交给浏览器前要换成字节;浏览器给的回应再换回 base64url 传回去。
import { post } from './api.js';

const enc = buf => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const dec = s => Uint8Array.from(atob(String(s).replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));

// 这个浏览器、这种打开方式下通行密钥能不能用:要安全上下文(https 或 localhost)和 WebAuthn 接口。
// 能用返回 '',不能用返回原因的代码(页面上换成话):browser = 浏览器不支持。
// (用 IP 地址、自签证书打开的,服务端在 admin/info 的 passkeyWhy 里说;证书不受信任时浏览器会在真正调用时拒绝。)
export function passkeyBlocked() {
  if (!window.isSecureContext || !window.PublicKeyCredential || !navigator.credentials) return 'browser';
  return '';
}

// cancelled 用户自己取消了、或者浏览器不让用(证书不受信任、超时):这些都是 NotAllowedError / SecurityError / AbortError
export const passkeyCancelled = e => !!e && ['NotAllowedError', 'AbortError', 'SecurityError'].includes(e.name);

// 绑定:password 是当前密码(服务端要核对),name 是给这把起的名字。成功返回服务端的回复(带最新的列表)。
// 这把认证器已经绑过(InvalidStateError)时抛出带 code = 'exists' 的错误。
export async function passkeyRegister(password, name) {
  const { sid, publicKey } = await post('admin/passkey/begin', { password });
  publicKey.challenge = dec(publicKey.challenge);
  publicKey.user.id = dec(publicKey.user.id);
  publicKey.excludeCredentials = (publicKey.excludeCredentials || []).map(c => ({ ...c, id: dec(c.id) }));
  let cred;
  try { cred = await navigator.credentials.create({ publicKey }); }
  catch (e) { if (e && e.name === 'InvalidStateError') e.code = 'exists'; throw e; }
  if (!cred) throw Object.assign(new Error('cancelled'), { name: 'NotAllowedError' });
  return post('admin/passkey/finish', {
    sid, name,
    clientDataJSON: enc(cred.response.clientDataJSON),
    attestationObject: enc(cred.response.attestationObject),
  });
}

// 登录:浏览器让人选一把通行密钥并验证本人,成功后服务端建好会话。
export async function passkeyLogin() {
  const { sid, publicKey } = await post('login/passkey/begin');
  publicKey.challenge = dec(publicKey.challenge);
  const a = await navigator.credentials.get({ publicKey });
  if (!a) throw Object.assign(new Error('cancelled'), { name: 'NotAllowedError' });
  return post('login/passkey/finish', {
    sid,
    id: enc(a.rawId),
    clientDataJSON: enc(a.response.clientDataJSON),
    authenticatorData: enc(a.response.authenticatorData),
    signature: enc(a.response.signature),
  });
}

// uaLabel 把浏览器标识(User-Agent)缩成「Chrome 131 · Windows」这样一眼能认的;认不出的返回空(页面上显示原文的开头)。
// 只挑常见的认,顺序有讲究:Edge / Opera 的标识里也带 Chrome,Chrome 的里也带 Safari。
export function uaLabel(ua) {
  ua = String(ua || '');
  if (!ua) return '';
  const pick = (re, name) => { const m = re.exec(ua); return m ? name + (m[1] ? ' ' + m[1] : '') : ''; };
  const browser = pick(/Edg(?:e|A|iOS)?\/(\d+)/, 'Edge') || pick(/OPR\/(\d+)/, 'Opera') || pick(/Firefox\/(\d+)/, 'Firefox') || pick(/FxiOS\/(\d+)/, 'Firefox')
    || pick(/CriOS\/(\d+)/, 'Chrome') || pick(/Chrome\/(\d+)/, 'Chrome') || (/Safari\//.test(ua) ? pick(/Version\/(\d+)/, 'Safari') || 'Safari' : '')
    || pick(/^curl\/(\d+(?:\.\d+)?)/, 'curl') || pick(/^(?:python-requests|Go-http-client|okhttp|axios|node)[/ ]?(\d+(?:\.\d+)?)?/i, ua.split(/[/ ]/)[0]);
  const os = /Windows NT/.test(ua) ? 'Windows' : /Android/.test(ua) ? 'Android' : /iPhone|iPad|iPod/.test(ua) ? 'iOS' : /Mac OS X|Macintosh/.test(ua) ? 'macOS'
    : /CrOS/.test(ua) ? 'ChromeOS' : /Linux/.test(ua) ? 'Linux' : '';
  return [browser, os].filter(Boolean).join(' · ');
}
