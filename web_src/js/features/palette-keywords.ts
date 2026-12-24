// what people call a page when they don't know its name, by the end of its address. English, like the search words in palette-search.ts
const pages: Record<string, string> = {
  '/inbox': 'todo waiting for me assigned mentions next up',
  '/notifications': 'alerts bell unread messages',
  '/notifications/subscriptions': 'following watching watched subscribed unwatch unsubscribe',
  '/explore/repos': 'discover browse search everything all public',
  '/repo/create': 'start project',
  '/repo/migrate': 'import mirror move bring clone from github gitlab bitbucket existing',
  '/org/create': 'create group team',
  '/issues': 'bugs tickets tasks',
  '/pulls': 'pr prs merge requests mr reviews changes',
  '/planning': 'board kanban backlog roadmap sprint table tasks',
  '/user/settings': 'my name bio picture avatar photo website',
  '/user/settings/account': 'change password email address delete my account',
  '/user/settings/notifications': 'email emails alerts mute stop less fewer notify notification settings preferences',
  '/user/settings/appearance': 'theme dark light mode night colours language font',
  '/user/settings/replies': 'canned templates snippets',
  '/user/settings/security': '2fa mfa totp two factor authenticator passkey webauthn yubikey linked accounts',
  '/user/settings/blocked_users': 'block ban someone',
  '/user/settings/applications': 'access token api key personal pat oauth apps bot script',
  '/user/settings/keys': 'ssh gpg public key sign signing verified commits push',
  '/user/settings/github': 'connect link sync account',
  '/user/settings/repos': 'my repositories',
  '/user/settings/organization': 'my groups leave team',
  '?tab=stars': 'favourites favorites bookmarks liked saved',
  '/user/login': 'log in account settings theme dark notifications keys tokens',
  '/user/logout': 'log out logoff leave switch account',
  '/-/admin': 'admin server site instance manage users',
  '/issues/new': 'report bug problem ticket ask request feature write',
  '/compare': 'open create new pr propose changes merge request',
  '/actions': 'ci cd pipelines builds workflows runs jobs tests checks logs',
  '/releases': 'versions downloads tags changelog',
  '/wiki': 'documentation docs pages',
  '/packages': 'registry container docker images npm libraries',
  '/projects': 'board boards kanban columns',
  '/activity': 'who works on this people members maintainers owner statistics stats contributors insights graphs history commits',
  '/-/private': 'private secret hidden branch folder security fix embargo',
  '/settings': 'rename name description visibility public private delete transfer archive general',
  '/settings/collaboration': 'invite add people members teams access permissions share give',
  '/settings/public_access': 'anonymous visitors guests',
  '/settings/branches': 'protect protected main branch protection rules required approvals reviews checks merge queue force push',
  '/settings/tags': 'protect protected versions',
  '/settings/hooks': 'webhook callback notify discord slack integration',
  '/settings/keys': 'deploy key ssh server read only',
  '/settings/agents': 'ai bot assistant assign automation',
  '/settings/github_sync': 'mirror github connect link copy',
  '/settings/actions/runners': 'runner machines self hosted build server agents ci',
  '/settings/actions/secrets': 'passwords credentials environment env keys ci tokens',
  '/settings/actions/variables': 'environment env config ci values',
  '/settings/actions/environments': 'deploy deployment staging production',
  '/settings/audit_logs': 'history who did what log security events',
  '/settings/lfs': 'large files storage',
};

export function fileKeywords(path: string): string | undefined {
  return /(?:^|\/)readme(?:\.[^/]*)?$/i.test(path) ? 'about introduction how run install start instructions' : undefined;
}

export function pageKeywords(url: string): string | undefined {
  const page = Object.keys(pages).filter((end) => url.endsWith(end)).sort((a, b) => b.length - a.length)[0];
  return page && pages[page];
}
