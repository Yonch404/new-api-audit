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
import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  test,
  vi,
} from 'vitest'

import { CommonLogAuditPreview } from '../columns/common-log-audit-preview'
import { RequestAuditDialog } from '../dialogs/request-audit-dialog'

const getRequestAuditPayloadByRequestId = vi.hoisted(() => vi.fn())

vi.mock('../../api', () => ({
  getRequestAuditPayloadByRequestId,
}))

function renderPreview(ui: ReactElement) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(ui, {
    wrapper: (props) => (
      <QueryClientProvider client={queryClient}>
        {props.children}
      </QueryClientProvider>
    ),
  })
}

describe('common log audit preview', () => {
  beforeAll(() => {
    Object.defineProperty(HTMLElement.prototype, 'getAnimations', {
      configurable: true,
      value: () => [],
    })
    return () => {
      Reflect.deleteProperty(HTMLElement.prototype, 'getAnimations')
    }
  })

  beforeEach(() => {
    getRequestAuditPayloadByRequestId.mockReset()
    getRequestAuditPayloadByRequestId.mockResolvedValue({
      success: true,
      data: { aggregated_text: 'Loaded full answer' },
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  test('keeps the question and tool answer on separate single lines and loads both on hover', async () => {
    vi.useFakeTimers()
    const question = `First line\n${'提问'.repeat(110)}`
    const answer = `[exec] ${'x'.repeat(220)}...`
    getRequestAuditPayloadByRequestId.mockResolvedValueOnce({
      success: true,
      data: {
        question_text: 'Complete question',
        aggregated_text: '[exec]\ngit status',
      },
    })
    const view = renderPreview(
      <CommonLogAuditPreview
        questionText={question}
        answerText={answer}
        requestId='req-tools'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={vi.fn()}
      />
    )
    const preview = screen.getByRole('button', { name: 'Audit' })
    for (const line of [question.replace('\n', ' '), answer]) {
      expect(screen.getByText(line)).toHaveClass(
        'line-clamp-1',
        'break-all',
        'whitespace-normal'
      )
    }
    expect(preview.textContent).toBe(`${question}${answer}`)
    expect(getRequestAuditPayloadByRequestId).not.toHaveBeenCalled()
    fireEvent.pointerEnter(preview, { pointerType: 'mouse' })
    fireEvent.mouseEnter(preview)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
      await vi.runOnlyPendingTimersAsync()
    })
    const tooltip = screen.getByRole('tooltip')
    expect(tooltip).toHaveTextContent('Complete question')
    expect(tooltip).toHaveTextContent('[exec] git status')
    expect(getRequestAuditPayloadByRequestId).toHaveBeenCalledWith(
      'req-tools',
      'conversation'
    )
    vi.useRealTimers()
    const user = userEvent.setup()
    view.rerender(
      <RequestAuditDialog
        open
        loading={false}
        onOpenChange={vi.fn()}
        onOpenRequestAudit={vi.fn()}
        auditRecord={{
          request_id: 'req-tools',
          question_text: question,
          aggregated_text: answer,
        }}
      />
    )
    await user.click(
      await screen.findByRole('button', { name: 'Copy User Question' })
    )
    expect(await navigator.clipboard.readText()).toBe('Complete question')
    await user.click(
      screen.getByRole('button', { name: 'Copy Answer Content' })
    )
    expect(await navigator.clipboard.readText()).toBe('[exec]\ngit status')
    expect(
      getRequestAuditPayloadByRequestId.mock.calls.filter(
        ([, section]) => section === 'conversation'
      )
    ).toHaveLength(1)
  })

  test('omits the question section for an answer-only dialog', async () => {
    renderPreview(
      <RequestAuditDialog
        open
        loading={false}
        onOpenChange={vi.fn()}
        onOpenRequestAudit={vi.fn()}
        auditRecord={{
          request_id: 'req-answer',
          question_text: '',
          aggregated_text: 'preview',
        }}
      />
    )
    expect(await screen.findByText('Loaded full answer')).toBeVisible()
    expect(screen.queryByText('User Question')).not.toBeInTheDocument()
  })

  test('keeps a question-only record actionable and preserves it when loading fails', async () => {
    vi.useFakeTimers()
    const onOpen = vi.fn()
    getRequestAuditPayloadByRequestId.mockRejectedValueOnce(
      new Error('unavailable')
    )
    renderPreview(
      <CommonLogAuditPreview
        questionText='Question only'
        requestId='req-question'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={onOpen}
      />
    )
    const preview = screen.getByRole('button', { name: 'Audit' })
    expect(preview).toHaveTextContent('Question only—')
    fireEvent.pointerEnter(preview, { pointerType: 'mouse' })
    fireEvent.mouseEnter(preview)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
      await vi.runOnlyPendingTimersAsync()
    })
    expect(screen.getByRole('tooltip')).toHaveTextContent('Question only')
    fireEvent.click(preview)
    expect(onOpen).toHaveBeenCalledWith('req-question')
  })

  test('collapses blank lines within the two-line list preview', () => {
    const answerText = `First paragraph\n\n  ${'回答内容'.repeat(55)}`

    renderPreview(
      <CommonLogAuditPreview
        answerText={answerText}
        hasAudit
        requestId='req-long-answer'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={() => undefined}
      />
    )

    const preview = screen.getByRole('button', { name: 'Audit' })
    const previewText = preview.querySelector('span')
    expect(preview.textContent).toBe(answerText)
    expect(previewText).toHaveClass(
      'line-clamp-2',
      'break-all',
      'whitespace-normal'
    )
  })

  test('opens the audit dialog when the answer preview is clicked', async () => {
    const user = userEvent.setup()
    const onOpen = vi.fn()

    renderPreview(
      <CommonLogAuditPreview
        answerText='Answer preview'
        hasAudit
        requestId='req-click'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={onOpen}
      />
    )

    await user.click(screen.getByRole('button', { name: 'Audit' }))

    expect(onOpen).toHaveBeenCalledWith('req-click')
  })

  test('loads the full answer in a matching-size themed popup after a half-second hover', async () => {
    vi.useFakeTimers()
    const answerText = 'Short answer preview'
    const fullAnswerText =
      '  First complete answer line\nSecond complete answer line.\n'
    getRequestAuditPayloadByRequestId.mockResolvedValue({
      success: true,
      data: { aggregated_text: fullAnswerText },
    })

    renderPreview(
      <CommonLogAuditPreview
        answerText={answerText}
        hasAudit
        requestId='req-hover'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={() => undefined}
      />
    )

    const preview = screen.getByRole('button', { name: 'Audit' })
    fireEvent.pointerMove(preview, { clientX: 120, clientY: 80 })
    fireEvent.pointerEnter(preview, { pointerType: 'mouse' })
    fireEvent.mouseEnter(preview)
    fireEvent.mouseMove(preview, { clientX: 120, clientY: 80 })

    await act(async () => {
      await vi.advanceTimersByTimeAsync(499)
    })
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()
    expect(getRequestAuditPayloadByRequestId).not.toHaveBeenCalled()

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
      await vi.runOnlyPendingTimersAsync()
    })
    const hoverPreview = screen.getByRole('tooltip')
    expect(hoverPreview.textContent).toBe(fullAnswerText)
    expect(getRequestAuditPayloadByRequestId).toHaveBeenCalledWith(
      'req-hover',
      'answer'
    )
    expect(hoverPreview).toHaveClass(
      'bg-popover',
      'text-popover-foreground',
      'max-h-64',
      'overflow-x-hidden',
      'overflow-y-auto',
      'overscroll-contain',
      'text-[13px]'
    )
    expect(hoverPreview.firstElementChild).toHaveClass(
      'min-w-0',
      'whitespace-pre-wrap',
      '[overflow-wrap:anywhere]'
    )
    expect(hoverPreview.parentElement).toHaveStyle({ position: 'fixed' })
  })

  test('keeps the answer preview open while the pointer moves into its scroll area', async () => {
    vi.useFakeTimers()

    renderPreview(
      <CommonLogAuditPreview
        answerText={'Scrollable answer line\n'.repeat(20)}
        hasAudit
        requestId='req-scroll-preview'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={() => undefined}
      />
    )

    const preview = screen.getByRole('button', { name: 'Audit' })
    fireEvent.pointerMove(preview, { clientX: 120, clientY: 80 })
    fireEvent.pointerEnter(preview, { pointerType: 'mouse' })
    fireEvent.mouseEnter(preview)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(500)
    })

    const hoverPreview = screen.getByRole('tooltip')
    fireEvent.pointerLeave(preview, { relatedTarget: hoverPreview })
    fireEvent.mouseLeave(preview, { relatedTarget: hoverPreview })
    fireEvent.pointerEnter(hoverPreview, { relatedTarget: preview })
    fireEvent.mouseEnter(hoverPreview, { relatedTarget: preview })

    await act(async () => {
      await vi.advanceTimersByTimeAsync(300)
    })

    expect(screen.getByRole('tooltip')).toBeInTheDocument()
  })

  test('does not present a missing audit record as an available audit', async () => {
    const user = userEvent.setup()
    const onOpen = vi.fn()

    renderPreview(
      <CommonLogAuditPreview
        answerText=''
        hasAudit={false}
        requestId='req-no-answer'
        auditLabel='Audit'
        unavailableLabel='Unavailable'
        onOpen={onOpen}
      />
    )

    const preview = screen.getByRole('button', { name: 'Audit' })
    expect(preview).toHaveTextContent('—')
    expect(preview).toBeDisabled()

    await user.click(preview)
    expect(onOpen).not.toHaveBeenCalled()
  })
})
