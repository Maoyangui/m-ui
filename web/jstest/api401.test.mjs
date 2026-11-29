// api.js 对 401 的处理:只有「没登录 / 会话没了」才回登录页;对话框里核对当前密码、验证码不对也是 401,那时人还登录着,
// 只把错误交给调用方(以前一律回登录页:绑通行密钥时输错一次当前密码,对话框后面的面板就变成了登录页 —— 实机走查时看到的)。
// 加载真实的 api.js;i18n / errmsg 是桩,fetch 是假的,不联网、不监听端口。
// 运行:node --test web/jstest/api401.test.mjs
import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const js = process.env.PANEL_JS || path.join(here, '..', 'assets', 'js');
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'api401-test-'));
after(() => fs.rmSync(dir, { recursive: true, force: true }));
fs.copyFileSync(path.join(js, 'api.js'), path.join(dir, 'api.js'));
fs.writeFileSync(path.join(dir, 'i18n.js'), 'export const t = (k) => k;');
fs.writeFileSync(path.join(dir, 'errmsg.js'), 'export const trErr = (m) => m;');

let next = { status: 200, body: {} };
globalThis.fetch = async () => ({ status: next.status, ok: next.status >= 200 && next.status < 300, json: async () => next.body });
const api = await import(pathToFileURL(path.join(dir, 'api.js')).href);
let kicked = [];
api.setUnauthorizedHandler((d) => kicked.push(d));
const call = async (status, body) => { next = { status, body }; kicked = []; let err = null; try { await api.post('x', {}); } catch (e) { err = e; } return err; };

test('会话没了的 401:回登录页,响应体交给登录页', async () => {
  let e = await call(401, { error: '未登录', selfSigned: false });
  assert.equal(e.status, 401);
  assert.equal(kicked.length, 1);
  assert.deepEqual(kicked[0], { error: '未登录', selfSigned: false });
  // 代理面板的带 scope
  e = await call(401, { error: '未登录', scope: 'reseller', selfSigned: true });
  assert.equal(kicked.length, 1);
  assert.equal(kicked[0].scope, 'reseller');
  // 老写法(只有「未登录」)也认
  await call(401, { error: '未登录' });
  assert.equal(kicked.length, 1);
});

test('人还登录着的 401(核对当前密码、验证码不对)和登录失败:不回登录页,错误原样给调用方', async () => {
  for (const body of [
    { error: '当前密码不对' },                 // 绑 / 删通行密钥
    { error: '原密码错误' },                   // 改用户名 / 密码
    { error: '密码错误' }, { error: '验证码错误' }, // 关两步验证
    { error: '用户名或密码错误' },              // 登录失败
    { error: '两步验证码错误', totp: true },
    { error: '通行密钥没有通过验证' },
  ]) {
    const e = await call(401, body);
    assert.equal(e.status, 401, body.error);
    assert.equal(e.message, body.error);
    assert.deepEqual(e.data, body, '响应体照样挂在错误上(登录页要读 totp)');
    assert.equal(kicked.length, 0, `「${body.error}」不该把人送回登录页`);
  }
});

test('不是 401 的错误:不回登录页', async () => {
  const e = await call(400, { error: '参数不对' });
  assert.equal(e.status, 400);
  assert.equal(kicked.length, 0);
});
