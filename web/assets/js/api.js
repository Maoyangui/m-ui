// 面板 API 客户端。所有请求同源相对路径,兼容任意面板路径前缀。
import { t } from './i18n.js';
import { trErr } from './errmsg.js';

const BASE = './api/';

export class ApiError extends Error {
  constructor(status, message) { super(message); this.status = status; }
}

let onUnauthorized = () => {};
export function setUnauthorizedHandler(fn) { onUnauthorized = fn; }
// 这个 401 是不是「会话没了」(鉴权那一层回的):error 是「未登录」,0.8.3 起还带 selfSigned(true / false)
const sessionGone = d => !!d && (d.error === '未登录' || typeof d.selfSigned === 'boolean');

// 普通接口 30 秒没回来就当失败(副机"测试"要等主机那边最多 25 秒,所以不能更短);
// 更新、签证书、装 WARP 这类长活由调用方自己传更长的 timeout,传 0 表示不限。
const DEFAULT_TIMEOUT = 30000;

// 传输层可替换:官网的静态 Live Demo 用同一套前端,只把这里换成内存里的演示数据,
// 不发任何网络请求。生产环境从不调用 setTransport,这段对它没有影响。
let transport = null;
export function setTransport(fn) { transport = fn; }

// 换页时放弃上一页还在路上的读取。页面渲染是排队的(上一页没画完,下一页不开始,见 app.js 的 route):
// 上一页有个接口慢(要问各台副机的、跑系统命令的,最久等到 30 秒超时),这时点下一页就一直「加载中」,看着像点了没反应。
// 只放弃读取(GET):新增 / 修改 / 删除照常跑完;调用方传 keep: true 的也不放弃。
// 被放弃的请求抛 ApiError,带 aborted = true、message 为空(接住它的地方就算拿去 toast 也不显示)。
let pageCtl = new AbortController();
export function abortPageLoads() { const old = pageCtl; pageCtl = new AbortController(); old.abort(); }
const abortedError = () => { const e = new ApiError(0, ''); e.aborted = true; return e; };
let qrUrlFn = null;
export function setQrUrl(fn) { qrUrlFn = fn; }

export async function api(path, opts = {}) {
  if (transport) return transport(path, opts);
  const { timeout = DEFAULT_TIMEOUT, keep, ...init } = opts;
  const nav = !keep && (!init.method || init.method === 'GET') ? pageCtl.signal : null;
  const ctl = timeout > 0 || nav ? new AbortController() : null;
  const timer = timeout > 0 ? setTimeout(() => ctl.abort(), timeout) : null;
  let left = false; // 换页了:这次读取不要了
  const onNav = () => { left = true; ctl.abort(); };
  if (nav) { if (nav.aborted) onNav(); else nav.addEventListener('abort', onNav, { once: true }); }
  let res, data;
  try {
    res = await fetch(BASE + path, {
      headers: { 'Content-Type': 'application/json' },
      ...init,
      signal: ctl ? ctl.signal : undefined,
    });
    data = await res.json().catch(() => ({})); // 读响应体时被放弃也算放弃:不能把读了一半的当成一个空对象交出去
  } catch (e) {
    if (left) throw abortedError();
    if (e && e.name === 'AbortError') throw new ApiError(0, t('api.timeout'));
    // 连不上(断网、面板正在重启):fetch 抛 TypeError,各家浏览器的原话不一样(Failed to fetch / Load failed / NetworkError…),
    // 都是英文技术词,换成一句看得懂的(11-22 实测调用日志「加载更多」断网时看到的)
    if (e instanceof TypeError) throw new ApiError(0, t('api.network'));
    throw e;
  } finally {
    if (timer) clearTimeout(timer);
    if (nav) nav.removeEventListener('abort', onNav);
  }
  if (left) throw abortedError();
  // 401 的响应体也交给登录页:代理面板的带 scope: 'reseller',还没登录也认得出是哪个面板
  // 只有「没登录 / 会话没了」的 401 才回登录页:那是鉴权那一层回的(error 是「未登录」,并明说 selfSigned)。对话框里核对
  // 当前密码、验证码不对(改密码、关两步验证、绑 / 删通行密钥),还有登录失败,也是 401 —— 那时人还登录着(或本来就在登录页),
  // 只把错误交给调用方。以前一律回登录页:输错一次当前密码,对话框后面的面板就变成了登录页(实机走查时看到的)
  if (res.status === 401) { if (sessionGone(data)) onUnauthorized(data); const e = new ApiError(401, trErr(data.error || '未登录')); e.data = data; throw e; }
  // 其它错误也把响应体挂在 e.data 上:换套餐的 409 带着 code、warnings 与 preview,界面要读
  if (!res.ok) { const e = new ApiError(res.status, trErr(data.error) || t('api.failed', { s: res.status })); e.data = data; throw e; }
  return data;
}

export const get = (path, opts) => api(path, opts);
export const post = (path, body, opts) => api(path, { method: 'POST', body: body === undefined ? undefined : JSON.stringify(body), ...opts });
export const put = (path, body, opts) => api(path, { method: 'PUT', body: JSON.stringify(body), ...opts });
export const del = (path, opts) => api(path, { method: 'DELETE', ...opts });
// 长活的预算:在线更新要下载几十 MB 再重启,一次测完所有上游要挨个等超时
export const LONG = { timeout: 600000 };
// 中等长度:签证书前的预检、单个上游测试、刷新外部订阅、副机测试/推送(主机侧最多等 25 秒)
export const SLOW = { timeout: 90000 };

// 上传文件(multipart),extra 为附加字段
export async function upload(path, file, extra = {}) {
  const fd = new FormData();
  fd.append('file', file, file.name);
  Object.entries(extra).forEach(([k, v]) => fd.append(k, v));
  let res;
  try { res = await fetch(BASE + path, { method: 'POST', body: fd }); }
  catch (e) { throw e instanceof TypeError ? new ApiError(0, t('api.network')) : e; } // 连不上:同 api()
  if (res.status === 401) { onUnauthorized(); throw new ApiError(401, trErr('未登录')); }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, trErr(data.error) || t('api.failed', { s: res.status }));
  return data;
}

// 二进制资源(二维码)直接返回 URL,由 <img> 加载
export const qrUrl = (userId, format) => qrUrlFn ? qrUrlFn(userId, format) : `${BASE}users/${userId}/qr?format=${format}&_=${Date.now()}`;
// 两步验证设置时的二维码(scope:主面板 'admin',代理面板 'self');演示站同样走 setQrUrl 换成现成的图
// 流量奖励里「捐赠奖池」的收款二维码(内容就是奖池地址);演示站同样走 setQrUrl
export const rewardQrUrl = (chain, addr) => qrUrlFn ? qrUrlFn('reward', chain, addr) : `${BASE}reward/qr?chain=${encodeURIComponent(chain)}`;
export const totpQrUrl = scope => qrUrlFn ? qrUrlFn('totp', scope) : `${BASE}${scope}/totp/qr?_=${Date.now()}`;
