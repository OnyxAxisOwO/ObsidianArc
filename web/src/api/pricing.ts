import { api } from './client';
import type { PricingResponse } from '@/lib/pricing';

// The model square's read-only catalogue. Lazy-loaded with the pricing page,
// so it never sits on the chat's first paint.
export function fetchPricing(signal?: AbortSignal): Promise<PricingResponse> {
  return api.get<PricingResponse>('/api/pricing', signal ? { signal } : undefined);
}
