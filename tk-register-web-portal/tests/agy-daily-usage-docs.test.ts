import assert from 'node:assert/strict';
import test from 'node:test';
import { curlExample, docTopics, endpoints, dailyUsageResponse } from '../src/docs/data';
import { agyDailyUsageFields, agyDailyUsageResponse, sampleAGYDailyUsage } from '../src/docs/agy-daily-usage-data';
import { recentDailyRange } from '../src/accounts/daily-usage';
import { setLanguage, t } from '../src/i18n';

test('AGY daily documentation exposes its independent batch endpoint and example', () => {
  assert.ok(docTopics.some(topic => topic.id === 'agy-daily-usage'));
  assert.equal(endpoints['agy-daily-usage'].path, '/vendors/tk-register-0/agy/accounts/daily-usage');
  assert.equal(endpoints['agy-daily-usage'].scope, 'accounts:read');
  assert.deepEqual(agyDailyUsageFields.map(field => field.name), ['username', 'accounts', 'date']);
  const curl = curlExample('agy-daily-usage', 'https://tk.example.test/tk-register/api/v1');
  assert.ok(curl.includes('/agy/accounts/daily-usage'));
  assert.deepEqual(JSON.parse(curl.split("<<'JSON'\n")[1].split('\nJSON')[0]), sampleAGYDailyUsage);
});

test('AGY response examples follow the independent API setting and distinguish zero from missing', () => {
  for (const rate of [7.2, 8, 7.123456]) {
    const totals = agyDailyUsageResponse(rate).data;
    assert.equal(totals.model_costs_enabled, false);
    assert.equal(Object.hasOwn(totals, 'model_totals'), false);
    assert.ok(totals.accounts.every(account => !Object.hasOwn(account, 'models')));
    const { data } = agyDailyUsageResponse(rate, true);
    assert.equal(data.model_costs_enabled, true);
    assert.ok(data.accounts.every(account => Array.isArray(account.models)));
    assert.deepEqual(data.summary, totals.summary, 'The API model switch must not change amounts or availability');
    assert.equal(data.accounts[1].cost_usd, '0.00');
    assert.deepEqual(data.accounts[1].models, []);
    assert.equal(data.accounts[2].cost_usd, null);
    assert.equal(data.accounts[3].status, 'not_found');
    const cents = (amount: string) => Math.round(Number(amount) * 100);
    assert.equal(data.model_totals!.reduce((sum, model) => sum + cents(model.cost_usd), 0), cents(data.summary.cost_usd));
  }
  assert.equal(dailyUsageResponse(7.2).data.model_costs_enabled, false, 'Claude example remains unchanged');
});

test('yesterday and month presets use Beijing date boundaries', () => {
  const now = new Date('2026-12-11T16:01:00Z');
  assert.deepEqual(recentDailyRange(1, now), { start: '2026-12-11', end: '2026-12-11' });
  assert.deepEqual(recentDailyRange(7, now), { start: '2026-12-05', end: '2026-12-11' });
  assert.deepEqual(recentDailyRange(30, now), { start: '2026-11-12', end: '2026-12-11' });
});

test('AGY daily labels and schedule are translated without changing Claude schedule', () => {
  setLanguage('zh-CN');
  assert.equal(t('AGY daily usage'), 'AGY 每日用量');
  assert.equal(t('Yesterday'), '昨天');
  assert.match(t('Collected daily at 03:30 (Asia/Shanghai) for the previous day.'), /03:30/);
  assert.match(t('Collected daily at 03:30 · Asia/Shanghai'), /03:30/);
  assert.match(t('Collected daily at 03:00 (Asia/Shanghai) for the previous day.'), /03:00/);
  setLanguage('en-US');
});
