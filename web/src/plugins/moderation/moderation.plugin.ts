import { api } from '@/api/client';
import { IconShield } from '@/icons';
import { absoluteTime } from '@/lib/format';
import { pluginStrings } from '@/plugins/registry';
import type { ArcPlugin } from '@/plugins/types';

const s = pluginStrings(
  {
    pageTitle: 'Content Moderation',
    pageHint: 'Filter prompts and outputs across web chat and /v1 API using keywords, regex rules, or an external moderation API.',
    secPolicyTitle: 'Moderation Rules',
    secPolicyHint: 'Applied before provider calls and quota reservations so blocked prompts cost nothing.',
    mdEnabled: 'Enable content moderation',
    checkPrompts: 'Inspect incoming prompts',
    checkOutputs: 'Inspect model outputs',
    keywords: 'Blocked keywords (comma or newline separated)',
    regexRules: 'Blocked regex rules (one RE2 pattern per line)',
    secApiTitle: 'External Moderation API & Strikes',
    secApiHint: 'Optional OpenAI-compatible /v1/moderations endpoint and automatic enforcement after repeated violations.',
    apiUrl: 'Moderation API URL',
    mdApiKey: 'API Key',
    apiModel: 'Moderation Model',
    failClosed: 'Fail closed on API error',
    strikeThreshold: '24h strike threshold (0 = off)',
    strikeAction: 'Automatic strike action',
    actionWarn: 'Log only',
    actionRestrictApi: 'Restrict API for 24h',
    actionSuspend: 'Suspend account (non-admin only)',
    testTitle: 'Test Moderation Rules',
    testText: 'Sample text',
    testRun: 'Run dry test',
    testPassed: 'Allowed — no moderation rule matched.',
    testBlocked: 'Blocked by rule: ',
    eventsTitle: 'Moderation Events',
    eventsEmpty: 'No moderation events recorded.',
    mdColUser: 'Account',
    mdColStage: 'Stage',
    mdColRule: 'Matched rule',
    mdColTime: 'Time',
    mdColSnippet: 'Excerpt',
    refusalBlocked: 'This message violates the instance content policy.',
  },
  {
    pageTitle: '内容审核与风控',
    pageHint: '在网页对话与 /v1 API 中通过敏感词、正则规则或外部审核接口过滤提示词与模型输出。',
    secPolicyTitle: '审核规则',
    secPolicyHint: '在调用上游模型与预扣配额之前执行拦截，被拒请求不消耗任何配额或余额。',
    mdEnabled: '启用内容审核',
    checkPrompts: '审核用户输入',
    checkOutputs: '审核模型输出',
    keywords: '敏感词列表（逗号或换行分隔）',
    regexRules: '正则拦截规则（每行一条 RE2 表达式）',
    secApiTitle: '外部审核接口与累计违规处置',
    secApiHint: '可选配置兼容 OpenAI /v1/moderations 的外部审核接口及 24 小时累计违规自动处置。',
    apiUrl: '审核接口 URL',
    mdApiKey: '接口密钥',
    apiModel: '审核模型',
    failClosed: '外部接口异常时默认拦截',
    strikeThreshold: '24 小时违规阈值（0 为关闭）',
    strikeAction: '自动处置动作',
    actionWarn: '仅记录日志',
    actionRestrictApi: '限制 API 访问 24 小时',
    actionSuspend: '封禁账户（管理员豁免）',
    testTitle: '测试审核规则',
    testText: '测试文本',
    testRun: '执行试运行测试',
    testPassed: '已放行——未命中任何审核规则。',
    testBlocked: '已拦截，命中规则：',
    eventsTitle: '审核拦截记录',
    eventsEmpty: '暂无拦截记录。',
    mdColUser: '账户',
    mdColStage: '阶段',
    mdColRule: '命中规则',
    mdColTime: '时间',
    mdColSnippet: '内容摘录',
    refusalBlocked: '该内容违反站点内容合规策略，已被拦截。',
  },
);

interface ModEvent {
  id: string;
  username: string;
  source: string;
  stage: string;
  action: string;
  rule: string;
  snippet: string;
  created_at: number;
}

const moderationPlugin: ArcPlugin = {
  name: 'moderation',
  icon: IconShield,
  refusals: {
    content_blocked: () => s('refusalBlocked'),
  },
  adminPages: [
    {
      slug: 'moderation',
      title: () => s('pageTitle'),
      hint: () => s('pageHint'),
      icon: IconShield,
      permission: 'security',
      keywords: ['moderation', 'filter', 'compliance', 'keywords', 'regex', 'safety'],
    },
  ],
  settings: [
    {
      id: 'moderation-rules',
      page: 'plugin:moderation',
      category: 'moderation',
      column: 0,
      title: () => s('secPolicyTitle'),
      hint: () => s('secPolicyHint'),
      icon: IconShield,
      controls: [
        { kind: 'switch', key: 'moderation.enabled', label: () => s('mdEnabled') },
        { kind: 'switch', key: 'moderation.check_prompts', label: () => s('checkPrompts') },
        { kind: 'switch', key: 'moderation.check_outputs', label: () => s('checkOutputs') },
        { kind: 'text', key: 'moderation.keywords', label: () => s('keywords'), placeholder: 'word1, word2' },
        { kind: 'text', key: 'moderation.regex_rules', label: () => s('regexRules'), placeholder: 'secret-\\d{4}' },
      ],
      defaults: {
        'moderation.enabled': 'true',
        'moderation.check_prompts': 'true',
        'moderation.check_outputs': 'false',
        'moderation.keywords': '',
        'moderation.regex_rules': '',
      },
    },
    {
      id: 'moderation-api',
      page: 'plugin:moderation',
      category: 'moderation',
      column: 1,
      title: () => s('secApiTitle'),
      hint: () => s('secApiHint'),
      icon: IconShield,
      controls: [
        { kind: 'text', key: 'moderation.api_url', label: () => s('apiUrl'), placeholder: 'https://api.openai.com/v1/moderations' },
        { kind: 'secret', key: 'moderation.api_key', label: () => s('mdApiKey'), placeholder: 'sk-…' },
        { kind: 'text', key: 'moderation.api_model', label: () => s('apiModel'), placeholder: 'omni-moderation-latest' },
        { kind: 'switch', key: 'moderation.fail_closed', label: () => s('failClosed') },
        { kind: 'text', key: 'moderation.strike_threshold', label: () => s('strikeThreshold'), placeholder: '0' },
        {
          kind: 'select',
          key: 'moderation.strike_action',
          label: () => s('strikeAction'),
          options: [
            { value: 'warn', label: () => s('actionWarn') },
            { value: 'restrict_api', label: () => s('actionRestrictApi') },
            { value: 'suspend', label: () => s('actionSuspend') },
          ],
        },
      ],
      defaults: {
        'moderation.api_url': '',
        'moderation.api_key': '',
        'moderation.api_model': 'omni-moderation-latest',
        'moderation.fail_closed': 'false',
        'moderation.strike_threshold': '0',
        'moderation.strike_action': 'warn',
      },
    },
  ],
  actionCards: [
    {
      id: 'moderation-test',
      page: 'plugin:moderation',
      title: () => s('testTitle'),
      icon: IconShield,
      controls: [
        { kind: 'textarea', key: 'text', label: () => s('testText'), rows: 3, required: true },
      ],
      button: {
        label: () => s('testRun'),
        async run(draft) {
          const res = await api.post<{ blocked: boolean; rule: string }>('/api/admin/moderation/test', { text: draft.text });
          return res.blocked ? `${s('testBlocked')}${res.rule}` : s('testPassed');
        },
      },
    },
  ],
  lists: [
    {
      id: 'moderation-events',
      page: 'plugin:moderation',
      title: () => s('eventsTitle'),
      empty: () => s('eventsEmpty'),
      icon: IconShield,
      columns: [
        { key: 'user', header: () => s('mdColUser') },
        { key: 'stage', header: () => s('mdColStage') },
        { key: 'rule', header: () => s('mdColRule') },
        { key: 'time', header: () => s('mdColTime'), secondary: true },
      ],
      async load(offset, limit) {
        const res = await api.get<{ events: ModEvent[]; total: number }>(`/api/admin/moderation/events?limit=${limit}&offset=${offset}`);
        return { rows: res.events as unknown as Array<Record<string, unknown>>, total: res.total };
      },
      cell(key, row) {
        const ev = row as unknown as ModEvent;
        if (key === 'user') return { title: ev.username || ev.id, sub: ev.source, mask: true };
        if (key === 'stage') return { title: ev.stage, badge: { tone: 'danger' } };
        if (key === 'rule') return { title: ev.rule, sub: ev.snippet };
        return { title: absoluteTime(ev.created_at) };
      },
      async detail(row) {
        const ev = row as unknown as ModEvent;
        return {
          title: ev.rule,
          badges: [{ label: `${ev.source} / ${ev.stage}`, tone: 'danger' }],
          fields: [
            { label: s('mdColUser'), value: ev.username, mask: true },
            { label: s('mdColRule'), value: ev.rule },
            { label: s('mdColSnippet'), value: ev.snippet, multiline: true },
            { label: s('mdColTime'), value: absoluteTime(ev.created_at) },
          ],
        };
      },
    },
  ],
};

export default moderationPlugin;
