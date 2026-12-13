import { api } from '@/api/client';
import { IconGift, IconKey, IconLayers, IconShield } from '@/icons';
import { absoluteTime } from '@/lib/format';
import { pluginStrings } from '@/plugins/registry';
import type { ArcPlugin, BadgeTone } from '@/plugins/types';

const s = pluginStrings(
  {
    pageTitle: 'Commerce & Billing',
    pageHint: 'Configure top-up plans, payment gateways, coupons, affiliate commissions, and ICP compliance notices.',
    billingTitle: 'Billing & Top-Up',
    billingIntro: 'Select a top-up or subscription plan below, or redeem a coupon code.',
    redeemTitle: 'Redeem Coupon',
    redeemCode: 'Coupon code',
    redeemSubmit: 'Redeem',
    redeemDone: 'Coupon redeemed successfully.',
    myOrders: 'My orders',
    noOrders: 'No orders yet.',
    plansEmpty: 'No plans are currently available.',
    buyBtn: 'Create order',
    gatewayLabel: 'Payment method',
    gatewayStripe: 'Stripe',
    gatewayEpay: 'EasyPay (Alipay / WeChat)',
    gatewayCustom: 'Online Checkout',
    gatewayManual: 'Manual / Offline Transfer',
    orderCreated: 'Order created. Follow the checkout link or payment instructions to complete.',
    secCurrencyTitle: 'Currency & Affiliate',
    secCurrencyHint: 'Display currency and inviter commission rate applied on paid top-up orders.',
    currencyCode: 'Currency code',
    currencySymbol: 'Currency symbol',
    affiliateRate: 'Affiliate commission (%)',
    secStripeTitle: 'Stripe Checkout',
    secStripeHint: 'Webhook endpoint: /api/plugins/commerce/webhooks/stripe',
    stripeSecret: 'Stripe Secret Key',
    stripeWebhook: 'Stripe Webhook Secret',
    stripeSuccess: 'Success Redirect URL',
    stripeCancel: 'Cancel Redirect URL',
    secEpayTitle: 'EasyPay (Alipay / WeChat)',
    secEpayHint: 'Webhook endpoint: /api/plugins/commerce/webhooks/epay',
    epayURL: 'EasyPay API URL',
    epayPID: 'Merchant PID',
    epayKey: 'Merchant Key',
    epayNotify: 'Notify URL (optional)',
    epayReturn: 'Return URL (optional)',
    epayPayType: 'Default payment channel',
    secCustomTitle: 'Custom Webhook & Manual Transfer',
    secCustomHint: 'Custom webhook endpoint: /api/plugins/commerce/webhooks/custom (X-Commerce-Signature HMAC-SHA256).',
    customSecret: 'Custom Webhook Secret',
    customCheckout: 'Custom Checkout URL Template',
    manualInstructions: 'Manual Transfer Instructions',
    secComplianceTitle: 'Compliance & Legal Disclosure',
    secComplianceHint: 'Exposed via /api/site and /api/plugins/commerce/info for storefront footers.',
    icpNumber: 'ICP Filing Number',
    psbNumber: 'PSB Filing Number',
    companyName: 'Operating Entity / Company Name',
    supportEmail: 'Support Email',
    createPlanTitle: 'Create Plan',
    planName: 'Plan name',
    planDesc: 'Description',
    planKind: 'Plan type',
    kindTopup: 'Wallet Top-Up',
    kindSub: 'Group Subscription',
    kindBundle: 'Bundle (Wallet + Group)',
    planPrice: 'Price',
    planWallet: 'Wallet credit',
    planGroupId: 'Group ID (optional)',
    planGroupDays: 'Group days',
    createPlanBtn: 'Create plan',
    planCreated: 'Plan created.',
    createCouponTitle: 'Create Coupon',
    couponCode: 'Code',
    couponKind: 'Reward type',
    couponWallet: 'Wallet credit',
    couponGroup: 'Group days',
    couponMaxUses: 'Max redemptions',
    couponNote: 'Note',
    createCouponBtn: 'Create coupon',
    couponCreated: 'Coupon created.',
    plansListTitle: 'Plans',
    plansListEmpty: 'No plans configured.',
    ordersListTitle: 'Orders',
    ordersListEmpty: 'No orders recorded.',
    couponsListTitle: 'Coupons',
    couponsListEmpty: 'No coupons created.',
    cmColName: 'Name',
    cmColKind: 'Type',
    cmColPrice: 'Price',
    cmColReward: 'Reward',
    cmColStatus: 'Status',
    cmColUser: 'Account',
    cmColPlan: 'Plan',
    cmColAmount: 'Amount',
    cmColTime: 'Created',
    cmColCode: 'Code',
    cmColUses: 'Uses',
    approveOrder: 'Approve & Fulfill',
    approveConfirm: 'Approve this pending order and credit the user?',
    orderApproved: 'Order fulfilled.',
    refundOrder: 'Refund & Clawback',
    refundConfirm: 'Refund this paid order and deduct its credited wallet balance?',
    orderRefunded: 'Order refunded.',
    deletePlan: 'Delete plan',
    deletePlanConfirm: 'Delete this plan?',
    planDeleted: 'Plan deleted.',
    deleteCoupon: 'Delete coupon',
    deleteCouponConfirm: 'Delete this coupon?',
    couponDeleted: 'Coupon deleted.',
    notifPaidTitle: 'Order paid',
    notifPaidBody: 'Your order has been fulfilled and credited.',
    refusalInvalidCoupon: 'Invalid or expired coupon code.',
    refusalCouponUsed: 'You have already redeemed this coupon.',
    refusalCouponExhausted: 'This coupon has reached its usage limit.',
  },
  {
    pageTitle: '商业化与支付',
    pageHint: '配置充值套餐、支付网关、优惠码、邀请返佣与备案合规信息。',
    billingTitle: '充值与套餐',
    billingIntro: '选择下方充值或订阅套餐，或在顶部输入优惠码兑换。',
    redeemTitle: '兑换优惠码',
    redeemCode: '优惠码',
    redeemSubmit: '立即兑换',
    redeemDone: '优惠码兑换成功。',
    myOrders: '我的订单',
    noOrders: '暂无订单记录。',
    plansEmpty: '当前暂无可购买套餐。',
    buyBtn: '创建订单',
    gatewayLabel: '支付方式',
    gatewayStripe: 'Stripe 支付',
    gatewayEpay: '易支付（支付宝 / 微信）',
    gatewayCustom: '在线收银台',
    gatewayManual: '人工转账 / 线下汇款',
    orderCreated: '订单已创建，请前往支付链接或按转账说明完成付款。',
    secCurrencyTitle: '币种与推广返佣',
    secCurrencyHint: '展示货币单位及受邀用户付款后的邀请人返佣比例。',
    currencyCode: '币种代码',
    currencySymbol: '币种符号',
    affiliateRate: '邀请返佣比例（%）',
    secStripeTitle: 'Stripe 支付网关',
    secStripeHint: '回调地址：/api/plugins/commerce/webhooks/stripe',
    stripeSecret: 'Stripe Secret Key',
    stripeWebhook: 'Stripe Webhook Secret',
    stripeSuccess: '支付成功跳转 URL',
    stripeCancel: '取消支付跳转 URL',
    secEpayTitle: '易支付（支付宝 / 微信）',
    secEpayHint: '回调地址：/api/plugins/commerce/webhooks/epay',
    epayURL: '易支付接口地址',
    epayPID: '商户 ID（PID）',
    epayKey: '商户密钥（KEY）',
    epayNotify: '异步通知地址（可选）',
    epayReturn: '同步跳转地址（可选）',
    epayPayType: '默认支付渠道',
    secCustomTitle: '自定义 Webhook 与人工转账',
    secCustomHint: '自定义回调地址：/api/plugins/commerce/webhooks/custom（HMAC-SHA256 请求头 X-Commerce-Signature）。',
    customSecret: '自定义 Webhook 密钥',
    customCheckout: '自定义收银台 URL 模板',
    manualInstructions: '人工转账说明',
    secComplianceTitle: '合规与备案信息',
    secComplianceHint: '通过 /api/site 与 /api/plugins/commerce/info 输出供页脚展示。',
    icpNumber: 'ICP 备案号',
    psbNumber: '公安网备号',
    companyName: '运营主体名称',
    supportEmail: '客服支持邮箱',
    createPlanTitle: '新建套餐',
    planName: '套餐名称',
    planDesc: '套餐描述',
    planKind: '套餐类型',
    kindTopup: '钱包充值',
    kindSub: '分组订阅',
    kindBundle: '组合包（余额 + 分组）',
    planPrice: '售价',
    planWallet: '到账余额',
    planGroupId: '目标分组 ID（可选）',
    planGroupDays: '分组有效天数',
    createPlanBtn: '创建套餐',
    planCreated: '套餐已创建。',
    createCouponTitle: '新建优惠码',
    couponCode: '优惠码',
    couponKind: '奖励类型',
    couponWallet: '钱包余额',
    couponGroup: '分组天数',
    couponMaxUses: '最大兑换次数',
    couponNote: '备注',
    createCouponBtn: '创建优惠码',
    couponCreated: '优惠码已创建。',
    plansListTitle: '套餐列表',
    plansListEmpty: '暂无套餐。',
    ordersListTitle: '订单列表',
    ordersListEmpty: '暂无订单。',
    couponsListTitle: '优惠码列表',
    couponsListEmpty: '暂无优惠码。',
    cmColName: '名称',
    cmColKind: '类型',
    cmColPrice: '价格',
    cmColReward: '权益',
    cmColStatus: '状态',
    cmColUser: '账户',
    cmColPlan: '套餐',
    cmColAmount: '金额',
    cmColTime: '创建时间',
    cmColCode: '优惠码',
    cmColUses: '已用/上限',
    approveOrder: '审核通过并到账',
    approveConfirm: '确认标记此订单已支付并立即发放余额/分组权益？',
    orderApproved: '订单已审核并到账。',
    refundOrder: '退款并扣回余额',
    refundConfirm: '确认退款并从该账户钱包扣回对应余额？',
    orderRefunded: '订单已退款。',
    deletePlan: '删除套餐',
    deletePlanConfirm: '确认删除该套餐？',
    planDeleted: '套餐已删除。',
    deleteCoupon: '删除优惠码',
    deleteCouponConfirm: '确认删除该优惠码？',
    couponDeleted: '优惠码已删除。',
    notifPaidTitle: '订单支付成功',
    notifPaidBody: '您的订单已完成支付，权益已自动到账。',
    refusalInvalidCoupon: '优惠码无效或已过期。',
    refusalCouponUsed: '您已经兑换过该优惠码。',
    refusalCouponExhausted: '该优惠码已达到使用次数上限。',
  },
);

interface PlanRow {
  id: string;
  name: string;
  description: string;
  kind: string;
  price: number;
  wallet_credit: number;
  group_id: string;
  group_days: number;
  enabled: boolean;
}

interface OrderRow {
  id: string;
  username: string;
  plan_name: string;
  gateway: string;
  status: string;
  amount: number;
  currency: string;
  wallet_credit: number;
  group_days: number;
  checkout_url: string;
  note: string;
  created_at: number;
}

function statusTone(status: string): BadgeTone {
  if (status === 'paid') return 'default';
  if (status === 'refunded' || status === 'cancelled') return 'danger';
  return 'warning';
}

const commercePlugin: ArcPlugin = {
  name: 'commerce',
  icon: IconGift,
  siteDisclosures(config) {
    const str = (key: string): string => (typeof config[key] === 'string' ? config[key].trim() : '');
    const items = [];
    const company = str('company_name');
    const icp = str('icp_number');
    const psb = str('psb_number');
    const email = str('support_email');
    if (company) items.push({ label: s('companyName'), text: company });
    if (icp) items.push({ label: s('icpNumber'), text: icp, href: 'https://beian.miit.gov.cn/' });
    if (psb) {
      const digits = psb.replace(/\D/g, '');
      items.push({
        label: s('psbNumber'),
        text: psb,
        ...(digits ? { href: `https://beian.mps.gov.cn/#/query/webSearch?code=${digits}` } : {}),
      });
    }
    if (email) {
      const validMail = /^[^\s<>]+@[^\s<>]+$/.test(email);
      items.push({
        label: s('supportEmail'),
        text: email,
        ...(validMail ? { href: `mailto:${email}` } : {}),
      });
    }
    return items;
  },
  refusals: {
    coupon_invalid: () => s('refusalInvalidCoupon'),
    coupon_already_used: () => s('refusalCouponUsed'),
    coupon_exhausted: () => s('refusalCouponExhausted'),
  },
  notifications: {
    commerce_order_paid: () => ({
      title: s('notifPaidTitle'),
      body: s('notifPaidBody'),
    }),
  },
  adminPages: [
    {
      slug: 'commerce',
      title: () => s('pageTitle'),
      hint: () => s('pageHint'),
      icon: IconGift,
      permission: 'usage,settings',
      keywords: ['commerce', 'payment', 'stripe', 'epay', 'wallet', 'coupon', 'icp'],
    },
  ],
  settings: [
    {
      id: 'commerce-currency',
      page: 'plugin:commerce',
      category: 'commerce',
      column: 0,
      title: () => s('secCurrencyTitle'),
      hint: () => s('secCurrencyHint'),
      icon: IconGift,
      controls: [
        { kind: 'text', key: 'commerce.currency_code', label: () => s('currencyCode'), placeholder: 'USD' },
        { kind: 'text', key: 'commerce.currency_symbol', label: () => s('currencySymbol'), placeholder: '$' },
        { kind: 'text', key: 'commerce.affiliate_rate_pct', label: () => s('affiliateRate'), placeholder: '0' },
      ],
      defaults: { 'commerce.currency_code': 'USD', 'commerce.currency_symbol': '$', 'commerce.affiliate_rate_pct': '0' },
    },
    {
      id: 'commerce-stripe',
      page: 'plugin:commerce',
      category: 'commerce',
      column: 0,
      title: () => s('secStripeTitle'),
      hint: () => s('secStripeHint'),
      icon: IconKey,
      controls: [
        { kind: 'secret', key: 'commerce.stripe_secret_key', label: () => s('stripeSecret'), placeholder: 'sk_live_…' },
        { kind: 'secret', key: 'commerce.stripe_webhook_secret', label: () => s('stripeWebhook'), placeholder: 'whsec_…' },
        { kind: 'text', key: 'commerce.stripe_success_url', label: () => s('stripeSuccess'), placeholder: 'https://…' },
        { kind: 'text', key: 'commerce.stripe_cancel_url', label: () => s('stripeCancel'), placeholder: 'https://…' },
      ],
      defaults: {
        'commerce.stripe_secret_key': '',
        'commerce.stripe_webhook_secret': '',
        'commerce.stripe_success_url': '',
        'commerce.stripe_cancel_url': '',
      },
    },
    {
      id: 'commerce-epay',
      page: 'plugin:commerce',
      category: 'commerce',
      column: 1,
      title: () => s('secEpayTitle'),
      hint: () => s('secEpayHint'),
      icon: IconLayers,
      controls: [
        { kind: 'text', key: 'commerce.epay_api_url', label: () => s('epayURL'), placeholder: 'https://pay.example.com' },
        { kind: 'text', key: 'commerce.epay_pid', label: () => s('epayPID'), placeholder: '1001' },
        { kind: 'secret', key: 'commerce.epay_key', label: () => s('epayKey'), placeholder: 'merchant key' },
        { kind: 'text', key: 'commerce.epay_notify_url', label: () => s('epayNotify'), placeholder: 'https://…' },
        { kind: 'text', key: 'commerce.epay_return_url', label: () => s('epayReturn'), placeholder: 'https://…' },
        {
          kind: 'select',
          key: 'commerce.epay_pay_type',
          label: () => s('epayPayType'),
          options: [
            { value: 'alipay', label: () => 'Alipay' },
            { value: 'wxpay', label: () => 'WeChat Pay' },
            { value: 'qqpay', label: () => 'QQ Pay' },
          ],
        },
      ],
      defaults: {
        'commerce.epay_api_url': '',
        'commerce.epay_pid': '',
        'commerce.epay_key': '',
        'commerce.epay_notify_url': '',
        'commerce.epay_return_url': '',
        'commerce.epay_pay_type': 'alipay',
      },
    },
    {
      id: 'commerce-custom',
      page: 'plugin:commerce',
      category: 'commerce',
      column: 1,
      title: () => s('secCustomTitle'),
      hint: () => s('secCustomHint'),
      icon: IconShield,
      controls: [
        { kind: 'secret', key: 'commerce.custom_webhook_secret', label: () => s('customSecret'), placeholder: 'shared secret' },
        { kind: 'text', key: 'commerce.custom_checkout_url', label: () => s('customCheckout'), placeholder: 'https://…/{order_id}' },
        { kind: 'text', key: 'commerce.manual_instructions', label: () => s('manualInstructions'), placeholder: 'Bank / QR instructions…' },
      ],
      defaults: {
        'commerce.custom_webhook_secret': '',
        'commerce.custom_checkout_url': '',
        'commerce.manual_instructions': '',
      },
    },
    {
      id: 'commerce-compliance',
      page: 'plugin:commerce',
      category: 'commerce',
      column: 0,
      title: () => s('secComplianceTitle'),
      hint: () => s('secComplianceHint'),
      icon: IconShield,
      controls: [
        { kind: 'text', key: 'commerce.icp_number', label: () => s('icpNumber'), placeholder: '京ICP备…' },
        { kind: 'text', key: 'commerce.psb_number', label: () => s('psbNumber'), placeholder: '京公网安备…' },
        { kind: 'text', key: 'commerce.company_name', label: () => s('companyName'), placeholder: 'Example Inc.' },
        { kind: 'text', key: 'commerce.support_email', label: () => s('supportEmail'), placeholder: 'billing@example.com' },
      ],
      defaults: {
        'commerce.icp_number': '',
        'commerce.psb_number': '',
        'commerce.company_name': '',
        'commerce.support_email': '',
      },
    },
  ],
  actionCards: [
    {
      id: 'commerce-create-plan',
      page: 'plugin:commerce',
      title: () => s('createPlanTitle'),
      icon: IconGift,
      controls: [
        { kind: 'text', key: 'name', label: () => s('planName'), required: true, placeholder: 'Pro 10 USD' },
        { kind: 'text', key: 'desc', label: () => s('planDesc'), placeholder: '10 credits + 30d Pro' },
        {
          kind: 'select',
          key: 'kind',
          label: () => s('planKind'),
          options: [
            { value: 'topup', label: () => s('kindTopup') },
            { value: 'subscription', label: () => s('kindSub') },
            { value: 'bundle', label: () => s('kindBundle') },
          ],
        },
        { kind: 'number', key: 'price', label: () => s('planPrice'), min: 0, step: 0.01, required: true },
        { kind: 'number', key: 'wallet_credit', label: () => s('planWallet'), min: 0, step: 0.01 },
        { kind: 'text', key: 'group_id', label: () => s('planGroupId'), placeholder: 'ULID' },
        { kind: 'number', key: 'group_days', label: () => s('planGroupDays'), min: 0, step: 1 },
      ],
      defaults: { kind: 'topup', price: '10', wallet_credit: '10', group_days: '0' },
      button: {
        label: () => s('createPlanBtn'),
        async run(draft) {
          await api.post('/api/admin/commerce/plans', {
            name: draft.name,
            description: draft.desc,
            kind: draft.kind,
            price: Number(draft.price || 0),
            wallet_credit: Number(draft.wallet_credit || 0),
            group_id: draft.group_id || '',
            group_days: Number(draft.group_days || 0),
            enabled: true,
          });
          return s('planCreated');
        },
      },
    },
    {
      id: 'commerce-create-coupon',
      page: 'plugin:commerce',
      title: () => s('createCouponTitle'),
      icon: IconKey,
      controls: [
        { kind: 'text', key: 'code', label: () => s('couponCode'), required: true, placeholder: 'WELCOME10' },
        {
          kind: 'select',
          key: 'kind',
          label: () => s('couponKind'),
          options: [
            { value: 'wallet_credit', label: () => s('couponWallet') },
            { value: 'group_days', label: () => s('couponGroup') },
          ],
        },
        { kind: 'number', key: 'wallet_credit', label: () => s('planWallet'), min: 0, step: 0.01 },
        { kind: 'text', key: 'group_id', label: () => s('planGroupId'), placeholder: 'ULID' },
        { kind: 'number', key: 'group_days', label: () => s('planGroupDays'), min: 0, step: 1 },
        { kind: 'number', key: 'max_uses', label: () => s('couponMaxUses'), min: 1, step: 1 },
        { kind: 'text', key: 'note', label: () => s('couponNote') },
      ],
      defaults: { kind: 'wallet_credit', wallet_credit: '5', max_uses: '10', group_days: '0' },
      button: {
        label: () => s('createCouponBtn'),
        async run(draft) {
          await api.post('/api/admin/commerce/coupons', {
            code: draft.code,
            kind: draft.kind,
            wallet_credit: Number(draft.wallet_credit || 0),
            group_id: draft.group_id || '',
            group_days: Number(draft.group_days || 0),
            max_uses: Number(draft.max_uses || 1),
            note: draft.note || '',
          });
          return s('couponCreated');
        },
      },
    },
  ],
  lists: [
    {
      id: 'commerce-plans',
      page: 'plugin:commerce',
      title: () => s('plansListTitle'),
      empty: () => s('plansListEmpty'),
      icon: IconLayers,
      columns: [
        { key: 'name', header: () => s('cmColName') },
        { key: 'kind', header: () => s('cmColKind') },
        { key: 'price', header: () => s('cmColPrice') },
        { key: 'reward', header: () => s('cmColReward') },
      ],
      async load() {
        const res = await api.get<{ plans: PlanRow[]; total: number }>('/api/admin/commerce/plans');
        return { rows: res.plans as unknown as Array<Record<string, unknown>>, total: res.total };
      },
      cell(key, row) {
        const p = row as unknown as PlanRow;
        if (key === 'name') return { title: p.name, sub: p.description };
        if (key === 'kind') return { title: p.kind };
        if (key === 'price') return { title: p.price.toFixed(2) };
        const parts: string[] = [];
        if (p.wallet_credit > 0) parts.push(`+${p.wallet_credit}`);
        if (p.group_days > 0) parts.push(`${p.group_days}d`);
        return { title: parts.join(' / ') || '—' };
      },
      async detail(row) {
        const p = row as unknown as PlanRow;
        return {
          title: p.name,
          fields: [
            { label: s('cmColKind'), value: p.kind },
            { label: s('cmColPrice'), value: p.price.toFixed(2) },
            { label: s('planWallet'), value: String(p.wallet_credit) },
            { label: s('planGroupDays'), value: String(p.group_days) },
          ],
          actions: [
            {
              id: 'delete',
              label: s('deletePlan'),
              danger: true,
              confirm: () => s('deletePlanConfirm'),
              async run() {
                await api.delete(`/api/admin/commerce/plans/${p.id}`);
                return s('planDeleted');
              },
            },
          ],
        };
      },
    },
    {
      id: 'commerce-orders',
      page: 'plugin:commerce',
      title: () => s('ordersListTitle'),
      empty: () => s('ordersListEmpty'),
      icon: IconGift,
      columns: [
        { key: 'user', header: () => s('cmColUser') },
        { key: 'plan', header: () => s('cmColPlan') },
        { key: 'amount', header: () => s('cmColAmount') },
        { key: 'status', header: () => s('cmColStatus') },
        { key: 'time', header: () => s('cmColTime'), secondary: true },
      ],
      async load(offset, limit) {
        const res = await api.get<{ orders: OrderRow[]; total: number }>(`/api/admin/commerce/orders?limit=${limit}&offset=${offset}`);
        return { rows: res.orders as unknown as Array<Record<string, unknown>>, total: res.total };
      },
      cell(key, row) {
        const o = row as unknown as OrderRow;
        if (key === 'user') return { title: o.username || o.id, mask: true };
        if (key === 'plan') return { title: o.plan_name || '—', sub: o.gateway };
        if (key === 'amount') return { title: `${o.currency} ${o.amount.toFixed(2)}` };
        if (key === 'status') return { title: o.status, badge: { tone: o.status === 'paid' ? 'default' : o.status === 'refunded' ? 'danger' : 'muted' } };
        return { title: absoluteTime(o.created_at) };
      },
      async detail(row) {
        const o = row as unknown as OrderRow;
        const actions = [];
        if (o.status === 'pending') {
          actions.push({
            id: 'approve',
            label: s('approveOrder'),
            confirm: () => s('approveConfirm'),
            async run() {
              await api.post(`/api/admin/commerce/orders/${o.id}/approve`, {});
              return s('orderApproved');
            },
          });
        }
        if (o.status === 'paid') {
          actions.push({
            id: 'refund',
            label: s('refundOrder'),
            danger: true,
            confirm: () => s('refundConfirm'),
            async run() {
              await api.post(`/api/admin/commerce/orders/${o.id}/refund`, {});
              return s('orderRefunded');
            },
          });
        }
        return {
          title: `${o.plan_name || o.id}`,
          badges: [{ label: o.status, tone: statusTone(o.status) }],
          fields: [
            { label: s('cmColUser'), value: o.username, mask: true },
            { label: s('cmColAmount'), value: `${o.currency} ${o.amount.toFixed(2)}` },
            { label: s('planWallet'), value: String(o.wallet_credit) },
            { label: s('cmColTime'), value: absoluteTime(o.created_at) },
          ],
          actions,
        };
      },
    },
    {
      id: 'commerce-coupons',
      page: 'plugin:commerce',
      title: () => s('couponsListTitle'),
      empty: () => s('couponsListEmpty'),
      icon: IconKey,
      columns: [
        { key: 'code', header: () => s('cmColCode') },
        { key: 'kind', header: () => s('cmColKind') },
        { key: 'uses', header: () => s('cmColUses') },
      ],
      async load(offset, limit) {
        const res = await api.get<{ coupons: Array<Record<string, unknown>>; total: number }>(`/api/admin/commerce/coupons?limit=${limit}&offset=${offset}`);
        return { rows: res.coupons, total: res.total };
      },
      cell(key, row) {
        if (key === 'code') return { title: String(row.code ?? ''), sub: String(row.note ?? '') };
        if (key === 'kind') return { title: String(row.kind ?? '') };
        return { title: `${row.used_count ?? 0} / ${row.max_uses ?? 1}` };
      },
      async detail(row) {
        const cid = String(row.id ?? '');
        return {
          title: String(row.code ?? ''),
          fields: [
            { label: s('cmColKind'), value: String(row.kind ?? '') },
            { label: s('planWallet'), value: String(row.wallet_credit ?? 0) },
            { label: s('cmColUses'), value: `${row.used_count ?? 0} / ${row.max_uses ?? 1}` },
          ],
          actions: [
            {
              id: 'delete',
              label: s('deleteCoupon'),
              danger: true,
              confirm: () => s('deleteCouponConfirm'),
              async run() {
                await api.delete(`/api/admin/commerce/coupons/${cid}`);
                return s('couponDeleted');
              },
            },
          ],
        };
      },
    },
  ],
  userPanels: [
    {
      slug: 'billing',
      menu: 'usage',
      title: () => s('billingTitle'),
      intro: () => s('billingIntro'),
      icon: IconGift,
      controls: [
        { kind: 'text', key: 'code', label: () => s('redeemCode'), required: true, maxLength: 48 },
      ],
      submit: {
        label: () => s('redeemSubmit'),
        async run(values) {
          await api.post('/api/plugins/commerce/coupons/redeem', { code: String(values.code ?? '') });
          return s('redeemDone');
        },
      },
      entries: {
        empty: () => s('plansEmpty'),
        async load() {
          const res = await api.get<{ plans: PlanRow[]; info: { currency_symbol?: string; currency_code?: string } }>('/api/plugins/commerce/catalog');
          const sym = res.info?.currency_symbol || '$';
          return res.plans.map((p) => ({
            id: p.id,
            title: `${p.name} — ${sym}${p.price.toFixed(2)}`,
            meta: [
              ...(p.wallet_credit > 0 ? [`+${p.wallet_credit}`] : []),
              ...(p.group_days > 0 ? [`${p.group_days}d`] : []),
            ],
            ...(p.description ? { note: p.description } : {}),
          }));
        },
        async open(planID) {
          const res = await api.get<{ plans: PlanRow[]; info: { currency_symbol?: string; gateways?: string[]; manual_instructions?: string } }>('/api/plugins/commerce/catalog');
          const plan = res.plans.find((p) => p.id === planID);
          const sym = res.info?.currency_symbol || '$';
          const gateways = res.info?.gateways ?? ['manual'];
          const gwLabel = (g: string): string => {
            if (g === 'stripe') return s('gatewayStripe');
            if (g === 'epay') return s('gatewayEpay');
            if (g === 'custom') return s('gatewayCustom');
            return s('gatewayManual');
          };
          const bodyText = plan?.description || res.info?.manual_instructions || '';
          return {
            title: plan ? plan.name : planID,
            ...(bodyText ? { body: bodyText } : {}),
            facts: plan
              ? [
                  { label: s('cmColPrice'), value: `${sym}${plan.price.toFixed(2)}` },
                  ...(plan.wallet_credit > 0 ? [{ label: s('planWallet'), value: String(plan.wallet_credit) }] : []),
                  ...(plan.group_days > 0 ? [{ label: s('planGroupDays'), value: String(plan.group_days) }] : []),
                ]
              : [],
            controls: [
              {
                kind: 'choice',
                key: 'gateway',
                label: () => s('gatewayLabel'),
                required: true,
                options: gateways.map((g) => ({ value: g, label: () => gwLabel(g) })),
              },
            ],
            defaults: { gateway: gateways[0] ?? 'manual' },
            submit: {
              label: s('buyBtn'),
              async run(values) {
                const created = await api.post<{ order: OrderRow; manual_instructions?: string }>('/api/plugins/commerce/orders', {
                  plan_id: planID,
                  gateway: String(values.gateway ?? gateways[0] ?? 'manual'),
                });
                if (created.order.checkout_url && /^https?:\/\//i.test(created.order.checkout_url)) {
                  window.open(created.order.checkout_url, '_blank', 'noopener,noreferrer');
                }
                return created.manual_instructions ? `${s('orderCreated')} ${created.manual_instructions}` : s('orderCreated');
              },
            },
          };
        },
      },
      mine: {
        title: () => s('myOrders'),
        empty: () => s('noOrders'),
        async load() {
          const res = await api.get<{ orders: OrderRow[] }>('/api/plugins/commerce/orders?limit=20');
          return res.orders.map((o) => ({
            id: o.id,
            title: `${o.plan_name || o.id} (${o.currency} ${o.amount.toFixed(2)})`,
            badge: { label: o.status, tone: statusTone(o.status) },
            meta: [o.gateway, absoluteTime(o.created_at)],
            ...(o.checkout_url && o.status === 'pending' ? { note: o.checkout_url } : {}),
          }));
        },
      },
    },
  ],
};

export default commercePlugin;
