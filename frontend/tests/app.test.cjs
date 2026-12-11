const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

const code = fs.readFileSync(path.join(__dirname, '../app.js'), 'utf8');
function setup({ simulateTimeout = false, receiptState = 'recorded' } = {}) {
  const ids = ['event-status','product-name','price','stock','event-time','user-id','buy','recover','message','order','order-status','order-id','order-amount','order-expiry','receipt-row','receipt-id','pay','refresh-order'];
  const elements = Object.fromEntries(ids.map(id => [id, {
    value: id === 'user-id' ? 'demo-user' : '', textContent: '', hidden: false, disabled: false, handlers: {}, classes: new Set(),
    addEventListener(type, callback) { this.handlers[type] = callback; },
    classList: { toggle() {}, contains() { return false; } },
  }]));
  let uuidCount = 0;
  const data = new Map();
  const state = { requests: [], lostOnce: false, hasOrder: false, paid: false };
  const response = (ok, status, value) => ({ ok, status, json: async () => value });
  const fetch = async (url, options = {}) => {
    const method = options.method || 'GET';
    state.requests.push({ url, method, headers: options.headers });
    if (url.startsWith('/api/v1/sale-events/')) return response(true, 200, { product_name: '商品', price_fen: 9900, available_quantity: 10, status: 'active', starts_at: '2026-01-01T00:00:00Z', ends_at: '2027-01-01T00:00:00Z' });
    if (url === '/api/v1/orders' && method === 'POST') {
      state.hasOrder = true;
      if (simulateTimeout && !state.lostOnce) {
        state.lostOnce = true;
        return new Promise((resolve, reject) => options.signal.addEventListener('abort', () => { const err = new Error('aborted'); err.name = 'AbortError'; reject(err); }, { once: true }));
      }
      if (!state.lostOnce) { state.lostOnce = true; throw new Error('network lost'); }
      return response(true, 200, { status: 'completed', order_id: 'order-1' });
    }
    if (url === '/api/v1/purchase-requests') return state.hasOrder ? response(true, 200, { status: 'completed', order_id: 'order-1' }) : response(false, 404, { status: 'request not found' });
    if (url === '/api/v1/orders/order-1/test-pay') { state.paid = true; return response(true, 200, { status: 'paid' }); }
    if (url === '/api/v1/orders/order-1/test-receipt') return response(true, 200, { state: receiptState, ...(receiptState === 'recorded' ? { id: 'receipt-1' } : {}), order_status: 'paid' });
    if (url === '/api/v1/orders/order-1') return response(true, 200, { id: 'order-1', status: state.paid ? 'paid' : 'pending_payment', amount_fen: 9900, expires_at: '2026-12-11T11:00:00Z' });
    throw new Error(`unexpected request: ${method} ${url}`);
  };
  vm.runInNewContext(code, {
    document: { getElementById: id => elements[id] }, location: { search: '' }, URLSearchParams, Date, JSON, Number, Error, AbortController, setTimeout: simulateTimeout ? (fn => setTimeout(fn, 0)) : setTimeout, clearTimeout,
    sessionStorage: { getItem: key => data.get(key) || null, setItem: (key, value) => data.set(key, value) },
    crypto: { randomUUID: () => `unique-${++uuidCount}` }, fetch,
  });
  return { elements, state, count: () => uuidCount };
}

test('lost response is recovered with original key and order can be paid', async () => {
  const { elements, state, count } = setup();
  await elements.buy.handlers.click();
  assert.match(elements.message.textContent, /操作未确认/);
  await elements.recover.handlers.click();
  assert.equal(elements['order-id'].textContent, 'order-1');
  assert.equal(elements['order-status'].textContent, '待支付');
  assert.equal(elements['order-amount'].textContent, '¥ 99.00');
  await elements.pay.handlers.click();
  assert.equal(elements['order-status'].textContent, '已支付');
  assert.equal(elements['receipt-id'].textContent, 'receipt-1');
  assert.equal(elements.pay.hidden, true);
  await elements.buy.handlers.click();
  const purchases = state.requests.filter(r => r.url === '/api/v1/orders');
  assert.equal(purchases.length, 2);
  assert.equal(purchases[0].headers['Idempotency-Key'], purchases[1].headers['Idempotency-Key']);
  assert.equal(count(), 1);
});

test('empty local user does not submit a purchase', async () => {
  const { elements, state } = setup();
  elements['user-id'].value = '  ';
  await elements.buy.handlers.click();
  assert.match(elements.message.textContent, /请输入/);
  assert.equal(state.requests.filter(r => r.url === '/api/v1/orders').length, 0);
});

test('timeout unlocks controls and preserves the key for recovery', async () => {
  const { elements, state, count } = setup({ simulateTimeout: true });
  await elements.buy.handlers.click();
  assert.match(elements.message.textContent, /请求超时/);
  assert.equal(elements.buy.disabled, false);
  await elements.recover.handlers.click();
  assert.equal(elements['order-id'].textContent, 'order-1');
  const first = state.requests.find(r => r.url === '/api/v1/orders');
  const lookup = state.requests.find(r => r.url === '/api/v1/purchase-requests');
  assert.equal(first.headers['Idempotency-Key'], lookup.headers['Idempotency-Key']);
  assert.equal(count(), 1);
});

test('paid orders without a receipt do not display a fabricated record', async () => {
  const { elements, state } = setup({ receiptState: 'not_recorded' });
  await elements.buy.handlers.click();
  state.paid = true;
  await elements.recover.handlers.click();
  assert.equal(elements['order-status'].textContent, '已支付');
  assert.equal(elements['receipt-id'].textContent, '暂无模拟支付记录');
});
