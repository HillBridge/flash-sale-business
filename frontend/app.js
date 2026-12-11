(() => {
  'use strict';
  const eventID = new URLSearchParams(location.search).get('event') || 'flash-demo';
  const $ = id => document.getElementById(id);
  const ui = Object.fromEntries(['event-status','product-name','price','stock','event-time','user-id','buy','recover','message','order','order-status','order-id','order-amount','order-expiry','receipt-row','receipt-id','pay','refresh-order'].map(id => [id, $(id)]));
  const user = () => ui['user-id'].value.trim();
  const storageKey = () => `flash-sale:${JSON.stringify([eventID, user()])}`;
  let busy = false;
  let orderID = '';
  const state = () => { try { return JSON.parse(sessionStorage.getItem(storageKey()) || '{}'); } catch { return {}; } };
  const save = data => sessionStorage.setItem(storageKey(), JSON.stringify({ ...state(), ...data }));
  const show = (message, error = false) => { ui.message.textContent = message; ui.message.classList.toggle('error', error); };
  const displayPrice = fen => `¥ ${(Number(fen) / 100).toFixed(2)}`;
  const date = value => new Date(value).toLocaleString('zh-CN', { hour12: false });
  const headers = key => ({ 'X-Local-User': user(), ...(key ? { 'Idempotency-Key': key } : {}) });
  async function api(path, options = {}) {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 10000);
    try {
      const response = await fetch(path, { cache: 'no-store', ...options, signal: controller.signal });
      const body = await response.json().catch(() => ({}));
      if (!response.ok) { const err = new Error(body.status || `请求失败 (${response.status})`); err.status = response.status; throw err; }
      return body;
    } catch (err) {
      if (err.name === 'AbortError') throw new Error('请求超时，结果尚未确认');
      throw err;
    } finally { clearTimeout(timer); }
  }
  async function run(action) {
    if (busy) return;
    if (!user() || user().length > 128) { show('请输入有效的模拟用户 ID。', true); return; }
    busy = true;
    for (const id of ['buy','recover','pay','refresh-order','user-id']) ui[id].disabled = true;
    try { await action(); } catch (err) { show(`操作未确认：${err.message}。请使用“查询最近请求”或再次点击抢购，系统会保留原请求标识。`, true); }
    finally { busy = false; for (const id of ['buy','recover','pay','refresh-order','user-id']) ui[id].disabled = false; }
  }
  async function loadEvent() {
    try {
      const event = await api(`/api/v1/sale-events/${encodeURIComponent(eventID)}`);
      ui['product-name'].textContent = event.product_name;
      ui.price.textContent = displayPrice(event.price_fen);
      ui.stock.textContent = event.available_quantity;
      ui['event-status'].textContent = ({ active: '进行中', upcoming: '未开始', ended: '已结束' })[event.status] || event.status;
      ui['event-time'].textContent = `活动时间 ${date(event.starts_at)} — ${date(event.ends_at)}`;
    } catch (err) { ui['event-status'].textContent = '加载失败'; show(`无法获取活动：${err.message}`, true); }
  }
  async function loadOrder(id) {
    const order = await api(`/api/v1/orders/${encodeURIComponent(id)}`, { headers: headers() });
    orderID = order.id; save({ orderID });
    ui.order.hidden = false;
    ui['order-id'].textContent = order.id;
    ui['order-status'].textContent = ({ pending_payment: '待支付', paid: '已支付', cancelled: '已取消', payment_review: '支付待核实' })[order.status] || order.status;
    ui['order-amount'].textContent = displayPrice(order.amount_fen);
    ui['order-expiry'].textContent = date(order.expires_at);
    ui.pay.hidden = order.status !== 'pending_payment';
    ui['receipt-row'].hidden = order.status !== 'paid';
    if (order.status === 'paid') {
      try {
        const receipt = await api(`/api/v1/orders/${encodeURIComponent(id)}/test-receipt`, { headers: headers() });
        ui['receipt-id'].textContent = receipt.state === 'recorded' ? receipt.id : '暂无模拟支付记录';
      } catch { ui['receipt-id'].textContent = '查询失败，请刷新订单'; }
    }
  }
  ui.buy.addEventListener('click', () => run(async () => {
    let key = state().key;
    if (!key) { key = crypto.randomUUID(); save({ key }); }
    show('正在提交请求，请稍候…');
    try {
      const result = await api('/api/v1/orders', { method: 'POST', headers: { ...headers(key), 'Content-Type': 'application/json' }, body: JSON.stringify({ event_id: eventID }) });
      if (result.order_id) { await loadOrder(result.order_id); show('抢购成功，订单已创建。'); }
      else show('请求已处理，请查询最近请求。');
    } catch (err) {
      if (err.message === 'sold_out') show('很遗憾，商品已售罄。', true);
      else throw err;
    } finally { await loadEvent(); }
  }));
  ui.recover.addEventListener('click', () => run(async () => {
    const saved = state();
    if (!saved.key) { show('当前用户还没有本页面保存的购买请求。'); return; }
    try {
      const result = await api('/api/v1/purchase-requests', { headers: headers(saved.key) });
      if (result.order_id) { await loadOrder(result.order_id); show('已找回购买结果。'); }
      else show(result.status === 'sold_out' ? '该请求的结果为售罄。' : '请求处理中，请稍后再查。');
    } catch (err) {
      if (err.status === 404) show('暂未查到结果，请稍后查询或使用原请求再次抢购。'); else throw err;
    }
    await loadEvent();
  }));
  ui.pay.addEventListener('click', () => run(async () => {
    if (!orderID) return;
    await api(`/api/v1/orders/${encodeURIComponent(orderID)}/test-pay`, { method: 'POST', headers: headers() });
    await loadOrder(orderID); await loadEvent(); show('模拟支付成功。本次操作不涉及真实资金。');
  }));
  ui['refresh-order'].addEventListener('click', () => run(async () => { if (orderID) { await loadOrder(orderID); await loadEvent(); show('订单状态已更新。'); } }));
  ui['user-id'].addEventListener('change', () => { orderID = ''; ui.order.hidden = true; show('已切换模拟用户。可查询该用户最近的请求。'); });
  loadEvent().then(() => { if (!ui.message.classList.contains('error')) show('准备就绪，使用本地模拟用户参与抢购。'); });
})();
