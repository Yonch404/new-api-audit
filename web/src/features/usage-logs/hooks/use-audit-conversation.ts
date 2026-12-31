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
import { useQuery } from '@tanstack/react-query'

import { requireServerSuccess } from '@/lib/server-error-message'

import { getRequestAuditPayloadByRequestId } from '../api'

export function useAuditConversation(
  requestId: string,
  questionPreview: string,
  answerPreview: string,
  enabled = true
) {
  const section = questionPreview ? 'conversation' : 'answer'
  const query = useQuery({
    queryKey: ['request-audit', 'payload', requestId, section],
    queryFn: async () => {
      const result = requireServerSuccess(
        await getRequestAuditPayloadByRequestId(requestId, section)
      )
      if (!result.success || !result.data) {
        throw new Error(result.message || 'Request audit unavailable')
      }
      return {
        question: result.data.question_text,
        answer: result.data.aggregated_text,
      }
    },
    enabled: enabled && requestId !== '',
    retry: false,
    staleTime: Infinity,
    meta: { errorToast: false },
  })
  return {
    question: query.data?.question ?? questionPreview,
    answer: query.data?.answer ?? answerPreview,
    fullQuestion: query.data?.question,
    fullAnswer: query.data?.answer,
    isFetching: query.isFetching,
  }
}
