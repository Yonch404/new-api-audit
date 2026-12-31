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
import { useMemo, useRef } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  HoverCard,
  HoverCardContent,
  HoverCardTrigger,
} from '@/components/ui/hover-card'
import { Separator } from '@/components/ui/separator'

import { useAuditConversation } from '../../hooks/use-audit-conversation'

const AUDIT_ANSWER_HOVER_DELAY_MS = 500
const AUDIT_ANSWER_HOVER_CLOSE_DELAY_MS = 200
const AUDIT_ANSWER_TEXT_SIZE = 'text-[13px] leading-relaxed'

function AuditHoverContent(props: {
  question: string
  answer: string
  requestId: string
}) {
  const { t } = useTranslation()
  const conversation = useAuditConversation(
    props.requestId,
    props.question,
    props.answer
  )
  return (
    <div
      className='min-w-0 [overflow-wrap:anywhere] whitespace-pre-wrap'
      aria-busy={conversation.isFetching}
    >
      {conversation.question && (
        <>
          <div className='text-muted-foreground text-xs font-medium'>
            {t('User Question')}
          </div>
          <div>{conversation.question}</div>
          <Separator className='my-2' />
          <div className='text-muted-foreground text-xs font-medium'>
            {t('Answer Content')}
          </div>
        </>
      )}
      {conversation.answer || '—'}
    </div>
  )
}

export function CommonLogAuditPreview(props: {
  questionText?: string
  answerText?: string
  hasAudit?: boolean
  requestId?: string
  auditLabel: string
  unavailableLabel: string
  onOpen: (requestId: string) => void
}) {
  const requestId = props.requestId?.trim() ?? ''
  const questionPreview = props.questionText?.trim() ?? ''
  const answerPreview = props.answerText ?? ''
  const hasPreview = Boolean(questionPreview || answerPreview)
  const canOpen = requestId !== '' && (props.hasAudit || hasPreview)
  const displayText = answerPreview || '—'
  let nativeTitle: string | undefined
  if (!hasPreview) {
    nativeTitle = canOpen ? props.auditLabel : props.unavailableLabel
  }
  const cursorPositionRef = useRef({ x: 0, y: 0 })
  const cursorAnchor = useMemo(
    () => ({
      getBoundingClientRect: () => {
        const { x, y } = cursorPositionRef.current
        return {
          bottom: y,
          height: 0,
          left: x,
          right: x,
          top: y,
          width: 0,
          x,
          y,
          toJSON: () => ({ x, y, width: 0, height: 0 }),
        } as DOMRect
      },
    }),
    []
  )

  return (
    <HoverCard>
      <HoverCardTrigger
        delay={AUDIT_ANSWER_HOVER_DELAY_MS}
        closeDelay={AUDIT_ANSWER_HOVER_CLOSE_DELAY_MS}
        render={
          <Button
            type='button'
            variant='ghost'
            className={`focus-visible:ring-ring block h-auto w-full min-w-0 border-0 bg-transparent p-0 text-left font-normal hover:bg-transparent focus-visible:ring-2 focus-visible:outline-none disabled:cursor-default ${AUDIT_ANSWER_TEXT_SIZE}`}
            data-disable-active-scale
            aria-label={props.auditLabel}
            title={nativeTitle}
            disabled={!canOpen}
            onPointerEnter={(event) => {
              cursorPositionRef.current = {
                x: event.clientX,
                y: event.clientY,
              }
            }}
            onPointerMove={(event) => {
              cursorPositionRef.current = {
                x: event.clientX,
                y: event.clientY,
              }
            }}
            onClick={(event) => {
              event.stopPropagation()
              if (canOpen) props.onOpen(requestId)
            }}
          />
        }
      >
        {questionPreview ? (
          <>
            {/* Allow wrapping during table sizing, then clamp each preview to one line. */}
            <span className='text-foreground line-clamp-1 break-all whitespace-normal'>
              {questionPreview}
            </span>
            <span className='text-muted-foreground line-clamp-1 break-all whitespace-normal'>
              {displayText}
            </span>
          </>
        ) : (
          <span className='text-muted-foreground hover:text-foreground line-clamp-2 break-all whitespace-normal transition-colors'>
            {displayText}
          </span>
        )}
      </HoverCardTrigger>
      {hasPreview && (
        <HoverCardContent
          role='tooltip'
          align='start'
          anchor={cursorAnchor}
          positionMethod='fixed'
          side='bottom'
          sideOffset={10}
          className={`max-h-64 w-80 max-w-[calc(100vw-2rem)] overflow-x-hidden overflow-y-auto overscroll-contain p-3 text-left ${AUDIT_ANSWER_TEXT_SIZE}`}
        >
          <AuditHoverContent
            question={questionPreview}
            answer={answerPreview}
            requestId={requestId}
          />
        </HoverCardContent>
      )}
    </HoverCard>
  )
}
