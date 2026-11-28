// 在线 IP 是集群里某台服务器自己的 IP:用户是经它的中转入口连进来的(出口服务器只看得到中转的 IP)。
// 用户详情的在线设备、线路详情的在线 IP 据此标「⇄ 服务器名」。
import { state } from './app.js';

// 中转入口的来源地址(和后端 runner.relaySources 同一套,改那边要一起改):每条启用线路上没暂停的中转入口 ——
// 手填的来源 IP、别处的中转填的地址、集群里当中转的那台服务器的公网 IPv4 / IPv6 和连接地址。
// 这些是中转机,不是用户的设备:不占设备名额(用户 11-20 定),数「在线设备」时不算。
export function relayIPs() {
  const set = new Set(), nodes = state.nodes || [];
  const add = s => { const a = String(s || '').trim().replace(/^\[|\]$/g, ''); if (a && /^[0-9a-f:.]+$/i.test(a)) set.add(a.toLowerCase()); };
  for (const l of state.lines || []) {
    if (l.enabled === false) continue;
    let fs = l.forwards;
    if (typeof fs === 'string') { try { fs = JSON.parse(fs); } catch { fs = null; } }
    for (const f of Array.isArray(fs) ? fs : []) {
      if (f.off) continue;
      String(f.src || '').split(',').forEach(add);
      if (!f.via) { add(f.host); continue; }
      const n = nodes.find(x => x.id === f.via);
      if (n) { add(n.publicIp); add(n.publicIp6); add(n.addr); }
    }
  }
  return set;
}
// 在线 IP 里去掉中转机的地址(数设备用);relay 不传就现算
export const deviceIPs = (ips, relay = relayIPs()) => (ips || []).filter(ip => !relay.has(String(ip).toLowerCase()));

// 地址比对前规整:去掉方括号、小写(连接地址里的 IPv6 常带方括号,探测到的 IPv6 大小写不一)
const normIP = s => String(s || '').trim().replace(/^\[|\]$/g, '').toLowerCase();
export function serverOfIP(ip) {
  const want = normIP(ip);
  if (!want) return '';
  for (const n of state.nodes || []) {
    if (normIP(n.publicIp) === want || normIP(n.publicIp6) === want || normIP(n.addr) === want) return n.name || '';
  }
  return '';
}

// viaOf 这个在线来源是不是你自己的某台服务器的地址;不是返回 null。
//   relay = true   那台是中转入口(在中转机名单里):用户是经它的入口进来的,这个来源不占设备名额。
//   relay = false  那台不是中转入口,只是来源地址正好是它:多半是用户在「经那台上网」的设备(虚拟机、旁路由)上又连了一条线路,
//                  套了一层代理。这是他自己的连接:照常算一台设备,那台和这台各记各的流量(不会少记)。
// 以前不分这两种,一律标成「⇄ 中转」(用户 11-29 看到虚拟机用户被标成中转,担心少计费)。
export function viaOf(ip, relay = relayIPs()) {
  const name = serverOfIP(ip);
  return name ? { name, relay: relay.has(String(ip).toLowerCase()) } : null;
}
