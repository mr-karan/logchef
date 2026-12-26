import { beforeEach, describe, expect, it, vi } from 'vitest';
import { createPinia, setActivePinia } from 'pinia';
import router from '../index';

vi.mock('@/views/auth/Login.vue', () => ({ default: { render: () => null } }));

describe('section redirects', () => {
  beforeEach(() => { setActivePinia(createPinia()); });

  // Signed out, the guard sends a real page to login and leaves Not Found alone.
  it.each([
    ['/logs?team=1&source=3', '/logs/explore?team=1&source=3'],
    ['/settings?from=menu', '/settings/profile?from=menu'],
    ['/admin/people?q=ann', '/admin/users?q=ann'],
  ])('opens %s as %s', async (from, to) => {
    await router.push(from);
    expect(router.currentRoute.value.name).toBe('Login');
    expect(router.currentRoute.value.query.redirect).toBe(to);
  });
});
