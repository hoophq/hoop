import { describe, expect, it } from 'vitest'
import { savedRoleSnackbar } from '@/pages/Roles/Configure/utils/mcpGateway'

describe('savedRoleSnackbar', () => {
  it('a plain save is a success', () => {
    expect(savedRoleSnackbar({ name: 'docs-mcp' }, 'docs-mcp')).toEqual({
      level: 'success',
      text: 'Resource Role "docs-mcp" updated.',
    })
  })

  it('an OAuth login the gateway refused is a warning with its reason', () => {
    const reason = 'the login was issued for https://b.example/mcp'
    expect(savedRoleSnackbar({ name: 'docs-mcp', mcp_oauth_warning: reason }, 'docs-mcp')).toEqual({
      level: 'warning',
      text: 'Saved, but the MCP OAuth login was not attached',
      description: reason,
    })
  })
})
