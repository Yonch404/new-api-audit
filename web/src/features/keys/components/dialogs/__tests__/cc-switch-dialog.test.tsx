/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { CCSwitchDialog } from '../cc-switch-dialog'

let queryClient: QueryClient

beforeEach(() => {
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
})

afterEach(() => {
  queryClient.clear()
})

function renderDialog(models = ['gpt-5.4', 'claude-sonnet-4-6']) {
  queryClient.setQueryData(['user-models-ccswitch'], {
    success: true,
    data: models,
  })
  render(
    <QueryClientProvider client={queryClient}>
      <CCSwitchDialog open onOpenChange={vi.fn()} tokenKey='test-only' />
    </QueryClientProvider>
  )
}

describe('CC Switch model selection', () => {
  const actorHeader =
    'http_headers = { "x-openai-actor-authorization" = "custom" }'

  it('opens a Codex import link with Responses WebSocket enabled for the selected provider', async () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    try {
      localStorage.setItem(
        'status',
        JSON.stringify({ server_address: 'https://gateway.example/new-api/' })
      )
      renderDialog()
      const user = userEvent.setup()
      await user.click(screen.getByRole('radio', { name: 'Codex' }))
      await user.click(screen.getByRole('combobox', { name: 'Primary Model' }))
      await user.click(screen.getByRole('option', { name: 'gpt-5.4' }))
      await user.click(screen.getByRole('button', { name: 'Open CC Switch' }))

      expect(open).toHaveBeenCalledTimes(1)
      const link = new URL(String(open.mock.calls[0][0]))
      expect(link.protocol).toBe('ccswitch:')
      const { searchParams } = link
      expect(searchParams.get('app')).toBe('codex')
      expect(searchParams.get('model')).toBe('gpt-5.4')
      expect(searchParams.get('endpoint')).toBe(
        'https://gateway.example/new-api/v1'
      )
      expect(searchParams.get('apiKey')).toBe('sk-test-only')
      expect(searchParams.get('configFormat')).toBe('toml')
      const [root, provider] = atob(searchParams.get('config') ?? '').split(
        '[model_providers.custom]'
      )
      expect(root).toContain('model_provider = "custom"')
      expect(provider).toContain('wire_api = "responses"')
      expect(provider).toContain('supports_websockets = true')
      expect(provider.split('\n')).toContain(actorHeader)
    } finally {
      localStorage.removeItem('status')
      open.mockRestore()
    }
  })

  it('exports an explicit false when the Codex WebSocket switch is turned off', async () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    renderDialog()
    const user = userEvent.setup()
    await user.click(screen.getByRole('radio', { name: 'Codex' }))
    const toggle = screen.getByRole('switch', {
      name: 'Enable Responses WebSocket',
    })
    expect(toggle).toBeChecked()
    await user.click(toggle)
    expect(toggle).not.toBeChecked()
    await user.click(screen.getByRole('combobox', { name: 'Primary Model' }))
    await user.click(screen.getByRole('option', { name: 'gpt-5.4' }))
    await user.click(screen.getByRole('button', { name: 'Open CC Switch' }))

    const { searchParams } = new URL(String(open.mock.calls[0][0]))
    const [, provider] = atob(searchParams.get('config') ?? '').split(
      '[model_providers.custom]'
    )
    expect(provider).toContain('supports_websockets = false')
    expect(provider.split('\n')).toContain(actorHeader)
    expect(searchParams.get('enabled')).toBe('true')
  })

  it.each(['Claude', 'Codex', 'Gemini'])(
    'opens %s models outside the clipping dialog and keeps the dialog open after selection',
    async (app) => {
      renderDialog()
      const user = userEvent.setup()
      await user.click(screen.getByRole('radio', { name: app }))
      if (app !== 'Codex') {
        expect(screen.queryByRole('switch')).not.toBeInTheDocument()
      }
      const input = screen.getByRole('combobox', { name: 'Primary Model' })

      await user.click(input)

      expect(input).toHaveAttribute('aria-expanded', 'true')
      const list = await screen.findByRole('listbox')
      const dialog = screen.getByRole('dialog', { name: 'Import to CC Switch' })
      // The dialog is translated and clips overflow. Its popup must escape
      // that containing block to remain aligned and fully visible.
      expect(dialog).not.toContainElement(list)
      await user.click(screen.getByRole('option', { name: 'gpt-5.4' }))
      await waitFor(() => expect(input).toHaveValue('gpt-5.4'))
      expect(input).toHaveAttribute('aria-expanded', 'false')
      expect(dialog).toBeVisible()
    }
  )

  it('filters model names and supports keyboard selection and Escape without closing the dialog', async () => {
    renderDialog()
    const user = userEvent.setup()
    await user.click(screen.getByRole('radio', { name: 'Codex' }))
    const input = screen.getByRole('combobox', { name: 'Primary Model' })
    await user.click(input)
    await user.type(input, 'sonnet')

    expect(
      screen.queryByRole('option', { name: 'gpt-5.4' })
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('option', { name: 'claude-sonnet-4-6' })
    ).toBeVisible()
    await user.keyboard('{ArrowDown}{Enter}')
    await waitFor(() => expect(input).toHaveValue('claude-sonnet-4-6'))
    await user.click(input)
    await user.keyboard('{Escape}')

    expect(input).toHaveValue('claude-sonnet-4-6')
    expect(input).toHaveAttribute('aria-expanded', 'false')
    expect(screen.getByRole('dialog')).toBeVisible()
  })

  it('shows an empty result when no models are available and updates an open dropdown when models arrive', async () => {
    renderDialog([])
    const user = userEvent.setup()
    await user.click(screen.getByRole('radio', { name: 'Codex' }))
    const input = screen.getByRole('combobox', { name: 'Primary Model' })
    await user.click(screen.getByRole('button', { name: 'Primary Model' }))

    expect(await screen.findByText('No models found')).toBeVisible()
    await act(async () => {
      queryClient.setQueryData(['user-models-ccswitch'], {
        success: true,
        data: ['gpt-5.4'],
      })
    })
    await user.click(await screen.findByRole('option', { name: 'gpt-5.4' }))
    await waitFor(() => expect(input).toHaveValue('gpt-5.4'))
  })

  it('lets users edit the provider name without opening a model dropdown', async () => {
    renderDialog()
    const user = userEvent.setup()
    const input = screen.getByRole('textbox', { name: 'Name' })

    await user.clear(input)
    await user.type(input, 'Development')

    expect(input).toHaveValue('Development')
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument()
  })
})
