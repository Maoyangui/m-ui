// 账本核对脚本的测试:node --test deploy/reward/check-ledger.test.mjs
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { checkLedger, checkGrowth, verdict } from './check-ledger.mjs';

const NOW = 1_800_000_000;
const SOL = 'Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB', TRON = 'TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t';
const A1 = '7xKXtg2CW87d97TXJSDpbD5jBkheTqA83TZRuJosgAsU', A2 = '11111111111111111111111111111112';
const good = () => ({
  v: 1, updatedAt: NOW - 60, payoutAt: NOW + 86400 * 200, orderRate: 0.4,
  pool: { total: 22.99, orderCount: 2, orderAmount: 29.98, orderShare: 11.99, donateCount: 2, donateAmount: 11, points: 5, addresses: 2 },
  chains: [{ chain: 'solana', address: SOL, received: 30.99 }, { chain: 'tron', address: TRON, received: 9.99 }],
  donate: { chain: 'solana', address: SOL, min: 1, max: 100000 },
  deposits: [
    { ts: NOW - 100, kind: 'donation', chain: 'solana', address: SOL, amount: 6.037, from: A1, tx: 'sig3', name: '老王' },
    { ts: NOW - 200, kind: 'donation', chain: 'solana', address: SOL, amount: 4.963, from: '', tx: 'sig2', name: '小李' },
    { ts: NOW - 300, kind: 'order', chain: 'solana', address: SOL, amount: 19.990013, from: A1, tx: 'sig1' },
    { ts: NOW - 400, kind: 'order', chain: 'tron', address: TRON, amount: 9.991237, from: TRON, tx: 'a'.repeat(64) },
  ],
  board: [{ address: A1, points: 4, panels: 2 }, { address: A2, points: 1, panels: 1 }, { address: SOL, points: 3, panels: 1, excluded: true, rule: 'same_src', reason: '这处来源上已经有别的地址在登记' }], // 被剔除的那 3 分不算进合计
  events: [],
});
const edit = fn => { const l = good(); fn(l); return l; };

test('没问题的账本:通过', () => {
  assert.deepEqual(checkLedger(good(), NOW), []);
  assert.deepEqual(verdict(good(), null, NOW), { code: 0, problems: [] });
});

test('写坏的、自相矛盾的:说出哪里不对', () => {
  const cases = [
    [l => { l.v = 2; }, /版本/],
    [l => { l.updatedAt = NOW + 3600; }, /更新时间/],
    [l => { l.orderRate = 1.5; }, /比例/],
    [l => { delete l.board; }, /缺/],
    [l => { l.chains[0].address = 'nope'; }, /收款地址不对/],
    [l => { l.chains[1].chain = 'solana'; }, /收款地址不对/],
    [l => { l.donate.address = A1; }, /捐赠地址不在收款地址里/],
    [l => { l.deposits[0].kind = 'gift'; }, /类型不对/],
    [l => { l.deposits[1].tx = 'sig3'; }, /交易号重复/],
    [l => { l.deposits[2].name = '不该有'; }, /订单,不该有留名/],
    [l => { delete l.deposits[1].name; }, /捐赠却没有留名/],
    [l => { l.deposits[0].name = 'x'.repeat(30); }, /写得不对/],
    [l => { l.pool.total = 99; }, /奖池 99 ≠/],
    [l => { l.pool.orderShare = 20; l.pool.total = 31; }, /≠ \(订单合计/],
    [l => { l.pool.orderCount = 3; }, /笔数对不上/],
    [l => { l.deposits[1].amount = 40; }, /金额对不上/],
    [l => { l.board[0].points = 9; }, /积分对不上/],
    [l => { l.board[1].address = A1; }, /地址重复/],
    [l => { l.board[0].address = TRON; }, /积分榜第 1 行/],
    [l => { l.board[0].points = -1; }, /积分榜第 1 行/],
  ];
  for (const [fn, why] of cases) {
    const problems = checkLedger(edit(fn), NOW);
    assert.ok(problems.some(p => why.test(p)), `${fn} → ${JSON.stringify(problems)}`);
    assert.equal(verdict(edit(fn), null, NOW).code, 1);
  }
  assert.deepEqual(checkLedger(null, NOW), ['不是一个 JSON 对象']);
});

test('只增不减:比分支上的少了、丢了已有的入账,不让提交', () => {
  const prev = good();
  const more = edit(l => { l.deposits.unshift({ ts: NOW - 10, kind: 'donation', chain: 'solana', address: SOL, amount: 2, from: A2, tx: 'sig4', name: '小张' }); l.pool.donateCount = 3; l.pool.donateAmount = 13; l.pool.total = 24.99; });
  assert.deepEqual(checkGrowth(prev, more), []);
  assert.equal(verdict(more, prev, NOW).code, 0);

  const wiped = edit(l => { l.deposits = []; l.board = []; l.pool = { total: 0, orderCount: 0, orderAmount: 0, orderShare: 0, donateCount: 0, donateAmount: 0, points: 0, addresses: 0 }; });
  assert.deepEqual(checkLedger(wiped, NOW), [], '一份空账本本身写法没错');
  const v = verdict(wiped, prev, NOW);
  assert.equal(v.code, 1, '但它比分支上的少:登记服务的库被清空了,拦住');
  assert.ok(v.problems.some(p => /total 比分支上的少了/.test(p)) && v.problems.some(p => /丢了 4 笔/.test(p)));

  const swapped = edit(l => { l.deposits[1].tx = 'other'; });
  assert.ok(checkGrowth(prev, swapped).some(p => /丢了 1 笔,比如 sig2/.test(p)));
  // 积分可以少(作弊的被作废),不算问题
  const voided = edit(l => { l.board[0].points = 2; l.pool.points = 3; });
  assert.equal(verdict(voided, prev, NOW).code, 0);
});

test('和分支上的一样:不用提交;分支上那份放了 6 小时以上:提交一次,把更新时间带上去', () => {
  const prev = edit(l => { l.updatedAt = NOW - 1800; });
  assert.equal(verdict(good(), prev, NOW).code, 3);
  const old = edit(l => { l.updatedAt = NOW - 7 * 3600; });
  assert.equal(verdict(good(), old, NOW).code, 0);
  const changed = edit(l => { l.board[1].points = 2; l.pool.points = 6; });
  assert.equal(verdict(changed, prev, NOW).code, 0);
});

// ---- 发放金额(payout.mjs)----
import { payout } from './payout.mjs';
test('发放:按积分比例,向下取到分;被剔除的不参加;发出去的不超过奖池', () => {
  const r = payout(good());
  // 奖池 22.99,A1 4 分、A2 1 分;SOL 那个地址被剔除着,它的 3 分不参加
  assert.deepEqual(r.rows, [{ address: A1, points: 4, share: 0.8, amount: 18.39 }, { address: A2, points: 1, share: 0.2, amount: 4.59 }]);
  assert.deepEqual([r.pool, r.points, r.paid, r.left], [22.99, 5, 22.98, 0.01]);
  // 三个人平分 100:每人 33.33,剩 0.01 留在奖池地址上
  const three = edit(l => { l.pool.total = 100; l.board = [A1, A2, SOL].map(address => ({ address, points: 7, panels: 1 })); });
  const t3 = payout(three);
  assert.deepEqual(t3.rows.map(x => x.amount), [33.33, 33.33, 33.33]);
  assert.deepEqual([t3.paid, t3.left], [99.99, 0.01]);
  // 没有人有积分:谁也不发,钱都留着
  const none = payout(edit(l => { l.board = []; }));
  assert.deepEqual([none.rows.length, none.paid, none.left], [0, 0, 22.99]);
  // 很大的数也不丢精度
  const big = payout(edit(l => { l.pool.total = 98765432.1; l.board = [{ address: A1, points: 999999, panels: 1 }, { address: A2, points: 1, panels: 1 }]; }));
  assert.deepEqual(big.rows.map(x => x.amount), [98765333.33, 98.76]);
  assert.ok(big.paid <= big.pool);
});

// ---- 人工确认发放的订单(note: manual)、订单取消后作废的入账(void) ----
// 在好账本上加一笔人工确认的(没有交易号)和一笔作废的:合计只多算人工确认的那一笔
const withMarks = () => edit(l => {
  l.deposits.push({ ts: NOW - 500, kind: 'order', chain: 'tron', address: TRON, amount: 18.003708, from: '', tx: '', note: 'manual' });
  l.deposits.push({ ts: NOW - 600, kind: 'order', chain: 'tron', address: TRON, amount: 18.007208, from: TRON, tx: 'b'.repeat(64), void: true });
  l.pool.orderCount = 3; l.pool.orderAmount = 47.98; l.pool.orderShare = 19.19; l.pool.total = 30.19;
});

test('人工确认的订单可以没有交易号;作废的留在逐笔里、不进合计', () => {
  assert.deepEqual(checkLedger(withMarks(), NOW), []);
  const cases = [
    [l => { l.deposits[2].tx = ''; }, /没有交易号/],                                  // 普通订单不能没有交易号
    [l => { l.deposits[0].note = 'manual'; }, /标记不对/],                             // 捐赠不能标人工确认
    [l => { l.deposits[4].note = 'whatever'; }, /标记不对/],
    [l => { l.deposits[0].void = true; }, /作废标记不对/],                             // 捐赠没有作废这一说
    [l => { l.deposits[5].void = 1; }, /作废标记不对/],
    [l => { l.pool.orderCount = 4; }, /笔数对不上/],                                   // 把作废的也数进去了
    [l => { l.pool.orderAmount = 65.99; l.pool.orderShare = 26.4; l.pool.total = 37.4; }, /金额对不上/],
  ];
  for (const [fn, why] of cases) {
    const l = withMarks(); fn(l);
    const problems = checkLedger(l, NOW);
    assert.ok(problems.some(p => why.test(p)), `${fn} → ${JSON.stringify(problems)}`);
  }
  // 两笔没有交易号的人工确认不算「交易号重复」
  const two = withMarks();
  two.deposits.push({ ts: NOW - 700, kind: 'order', chain: 'tron', address: TRON, amount: 10, from: '', tx: '', note: 'manual' });
  two.pool.orderCount = 4; two.pool.orderAmount = 57.98; two.pool.orderShare = 23.19; two.pool.total = 34.19;
  assert.deepEqual(checkLedger(two, NOW), []);
});

test('只增不减的例外:订单取消后那一笔标成作废,合计正好少掉它;少得更多、或者把它整笔拿掉都不行', () => {
  const prev = good();
  // 9.991237 的那笔订单退款了
  const refunded = edit(l => { l.deposits[3].void = true; l.pool.orderCount = 1; l.pool.orderAmount = 19.99; l.pool.orderShare = 8; l.pool.total = 19; });
  assert.deepEqual(checkLedger(refunded, NOW), []);
  assert.deepEqual(checkGrowth(prev, refunded), []);
  assert.equal(verdict(refunded, prev, NOW).code, 0);
  // 标了一笔作废,合计却少了两笔的钱
  const tooMuch = edit(l => { l.deposits[3].void = true; l.pool.orderCount = 1; l.pool.orderAmount = 19.99; l.pool.orderShare = 8; l.pool.total = 9; l.pool.donateCount = 1; l.pool.donateAmount = 1; });
  assert.ok(checkGrowth(prev, tooMuch).some(p => /比分支上的少了/.test(p)));
  // 不标作废、直接拿掉
  const removed = edit(l => { l.deposits.splice(3, 1); l.pool.orderCount = 1; l.pool.orderAmount = 19.99; l.pool.orderShare = 8; l.pool.total = 19; });
  assert.ok(checkGrowth(prev, removed).some(p => /丢了 1 笔/.test(p)));
  assert.ok(checkGrowth(prev, removed).some(p => /比分支上的少了/.test(p)));
  // 上一份里就已经作废的,这一份不能再拿它解释新的减少
  const prevVoid = refunded;
  const again = edit(l => { l.deposits[3].void = true; l.pool.orderCount = 0; l.pool.orderAmount = 0; l.pool.orderShare = 0; l.pool.total = 11; l.deposits[2].void = undefined; });
  assert.ok(checkGrowth(prevVoid, again).some(p => /比分支上的少了/.test(p)));
  // 没有交易号的人工确认订单:两份之间拿时间和金额认,不会被当成丢了
  const m1 = withMarks(), m2 = withMarks();
  m2.updatedAt = NOW - 10;
  assert.deepEqual(checkGrowth(m1, m2), []);
  m2.deposits = m2.deposits.filter(d => d.note !== 'manual');
  assert.ok(checkGrowth(m1, m2).some(p => /丢了 1 笔,比如 manual:/.test(p)));
});

// ---- 邀请订单扣返佣(用户 2026-11-30)、BSC 的入账 ----
const BSC = '0xa3DBd8AB15707CABe18A408b2A02946aB102fB94';
// 19.990013 的那笔是邀请来的,返佣 3.998(20%):订单计入 (29.98 − 4) × 40% = 10.39
const withFees = () => edit(l => {
  l.deposits[2].commission = 3.998;
  Object.assign(l.pool, { commissionCount: 1, commissionAmount: 4, orderShare: 10.39, total: 21.39 });
});
// 再加一笔 BSC 的邀请订单 18.003621,返佣 3.6:订单计入 (47.98 − 7.6) × 40% = 16.15
const withBsc = () => {
  const l = withFees();
  l.otherChains = [{ chain: 'bsc', address: BSC, received: 18 }];
  l.deposits.push({ ts: NOW - 450, kind: 'order', chain: 'bsc', address: BSC, amount: 18.003621, commission: 3.6, from: '', tx: '0x' + 'ab'.repeat(32) });
  Object.assign(l.pool, { orderCount: 3, orderAmount: 47.98, commissionCount: 2, commissionAmount: 7.6, orderShare: 16.15, total: 27.15 });
  return l;
};

test('邀请订单:订单计入的是扣掉返佣之后的 40%;返佣只有订单有、不超过那一笔;合计和逐笔要对得上', () => {
  assert.deepEqual(checkLedger(withFees(), NOW), []);
  assert.deepEqual(checkLedger(withBsc(), NOW), []);
  const cases = [
    [l => { l.pool.orderShare = 11.99; l.pool.total = 22.99; }, /≠ \(订单合计 29\.98 − 邀请返佣 4\)/], // 忘了扣返佣
    [l => { l.deposits[0].commission = 1; }, /返佣不对/],                                             // 捐赠没有返佣
    [l => { l.deposits[2].commission = 20; }, /返佣不对/],                                            // 比这一笔还多
    [l => { l.deposits[2].commission = 0; }, /返佣不对/],                                             // 有这一项就得大于 0
    [l => { l.deposits[2].commission = '3.998'; }, /返佣不对/],
    [l => { l.pool.commissionCount = 2; }, /返佣对不上/],
    [l => { l.pool.commissionAmount = 5; l.pool.orderShare = 9.99; l.pool.total = 20.99; }, /返佣对不上/],
    [l => { l.pool.commissionAmount = 40; l.pool.orderShare = 0; l.pool.total = 11; }, /比订单合计 29\.98(.*)还多/],
    [l => { l.pool.commissionAmount = -1; }, /commissionAmount 不对/],
  ];
  for (const [fn, why] of cases) {
    const l = withFees(); fn(l);
    const problems = checkLedger(l, NOW);
    assert.ok(problems.some(p => why.test(p)), `${fn} → ${JSON.stringify(problems)}`);
  }
  // 作废的那一笔带着返佣(它计入的时候扣过):不进合计,也不进返佣合计
  const refunded = withFees();
  refunded.deposits[2].void = true;
  Object.assign(refunded.pool, { orderCount: 1, orderAmount: 9.99, commissionCount: 0, commissionAmount: 0, orderShare: 4, total: 15 });
  assert.deepEqual(checkLedger(refunded, NOW), []);
  // 之前的账本没有返佣这两项:按 0 算,照样通过
  assert.deepEqual(checkLedger(good(), NOW), []);
});

test('BSC:逐笔入账认它;chains 那一栏只许 TRON / Solana(0.8.3 及以前的面板见到别的链整份不认),BSC 的收款地址在 otherChains', () => {
  const cases = [
    [l => { l.chains.push({ chain: 'bsc', address: BSC, received: 18 }); l.otherChains = []; }, /收款地址不对: bsc/],
    [l => { l.otherChains[0].chain = 'tron'; }, /收款地址不对: tron/],
    [l => { l.otherChains[0].address = BSC.slice(0, 41); }, /收款地址不对: bsc/],
    [l => { l.otherChains.push({ chain: 'bsc', address: BSC, received: 0 }); }, /收款地址有重复/],
    [l => { l.otherChains = { bsc: BSC }; }, /otherChains 不对/],
    [l => { l.deposits[4].chain = 'eth'; }, /链或收款地址不对/],
    [l => { l.deposits[4].address = SOL; }, /链或收款地址不对/],
    [l => { l.deposits[3].chain = 'bsc'; }, /链或收款地址不对/],
  ];
  for (const [fn, why] of cases) {
    const l = withBsc(); fn(l);
    const problems = checkLedger(l, NOW);
    assert.ok(problems.some(p => why.test(p)), `${fn} → ${JSON.stringify(problems)}`);
  }
});

test('只增不减:已经在账上的订单,返佣只能变少(后台作废了返佣)不能变多;邀请订单退款时合计少掉的是它扣完返佣计入的那部分', () => {
  // 从没有返佣这一项的老账本,到第一份带返佣的:返佣都在新的入账上,没问题
  const prev = good();
  const next = edit(l => {
    l.deposits.unshift({ ts: NOW - 50, kind: 'order', chain: 'tron', address: TRON, amount: 18.004446, commission: 3.6, from: TRON, tx: 'c'.repeat(64) });
    Object.assign(l.pool, { orderCount: 3, orderAmount: 47.99, commissionCount: 1, commissionAmount: 3.6, orderShare: 17.76, total: 28.76 });
  });
  assert.deepEqual(checkLedger(next, NOW), []);
  assert.deepEqual(checkGrowth(prev, next), []);
  // 已经带着返佣这一项的账本(功能上线之后的)里,计入着的那笔 19.99 突然被扣了返佣:奖池悄悄少了,不让提交
  const prevNew = edit(l => { l.pool.commissionCount = 0; l.pool.commissionAmount = 0; });
  const sneaky = withFees();
  assert.ok(checkGrowth(prevNew, sneaky).some(p => /sig1 的返佣变多了:0 → 3\.998/.test(p)), JSON.stringify(checkGrowth(prevNew, sneaky)));
  assert.ok(checkGrowth(prevNew, sneaky).some(p => /total 比分支上的少了/.test(p)));
  assert.equal(verdict(sneaky, prevNew, NOW).code, 1);
  // 过渡:上一份是功能上线前出的(合计里没有 commissionAmount),老订单这一次补扣返佣能过,合计少的正好是 3.998 × 40%;
  // 少得比这还多不行;补扣过之后(上一份带着 commissionAmount)再变多照旧拦(上面那条)
  assert.deepEqual(checkGrowth(prev, sneaky), []);
  assert.equal(verdict(sneaky, prev, NOW).code, 0);
  const sneakyMore = edit(l => { l.deposits[2].commission = 3.998; Object.assign(l.pool, { commissionCount: 1, commissionAmount: 4, orderShare: 10.39, total: 20.39, donateAmount: 10 }); });
  assert.ok(checkGrowth(prev, sneakyMore).some(p => /total 比分支上的少了.*老订单补扣返佣 3\.998/.test(p)), JSON.stringify(checkGrowth(prev, sneakyMore)));
  // 后台作废了那笔返佣:这一笔改按全额计入,奖池变多,没问题
  assert.deepEqual(checkGrowth(withFees(), good()), []);
  // 那笔邀请订单退款了:少掉的是 (19.990013 − 3.998) × 40% = 6.40
  const before = withFees();
  const refunded = edit(l => { l.deposits[2].commission = 3.998; l.deposits[2].void = true; Object.assign(l.pool, { orderCount: 1, orderAmount: 9.99, commissionCount: 0, commissionAmount: 0, orderShare: 4, total: 15 }); });
  assert.deepEqual(checkLedger(refunded, NOW), []);
  assert.deepEqual(checkGrowth(before, refunded), []);
  // 少得比那部分多(按没扣返佣的全额 8 少):不让提交
  const tooMuch = edit(l => { l.deposits[2].commission = 3.998; l.deposits[2].void = true; Object.assign(l.pool, { orderCount: 1, orderAmount: 9.99, commissionCount: 0, commissionAmount: 0, orderShare: 4, total: 13.39, donateAmount: 9.39 }); });
  assert.ok(checkGrowth(before, tooMuch).some(p => /total 比分支上的少了/.test(p)), JSON.stringify(checkGrowth(before, tooMuch)));
});
