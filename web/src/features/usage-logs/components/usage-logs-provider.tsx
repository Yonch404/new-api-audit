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
/* eslint-disable react-refresh/only-export-components */
import {
  createContext,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { useIsAdmin } from '@/hooks/use-admin'
import { useStatus } from '@/hooks/use-status'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import {
  getRequestAuditByMjId,
  getRequestAuditByRequestId,
  getRequestAuditByTaskId,
} from '../api'
import type { ChannelAffinityInfo, RequestAuditRecord } from '../types'

export type LogsViewScope = 'all' | 'self'
export type LogsViewAccess = 'self' | 'admin' | 'root'

export function resolveLogsViewAccess(
  role: number,
  viewScope: LogsViewScope
): LogsViewAccess {
  if (viewScope !== 'all' || role < ROLE.ADMIN) return 'self'
  return role === ROLE.SUPER_ADMIN ? 'root' : 'admin'
}

interface UsageLogsContextValue {
  selectedUserId: number | null
  setSelectedUserId: (userId: number | null) => void
  userInfoDialogOpen: boolean
  setUserInfoDialogOpen: (open: boolean) => void
  affinityTarget: ChannelAffinityInfo | null
  setAffinityTarget: (target: ChannelAffinityInfo | null) => void
  affinityDialogOpen: boolean
  setAffinityDialogOpen: (open: boolean) => void
  sensitiveVisible: boolean
  setSensitiveVisible: (visible: boolean) => void
  canViewRequestAudit: boolean
  auditDialogOpen: boolean
  auditRecord: RequestAuditRecord | null
  auditLoading: boolean
  openAuditByRequestId: (requestId: string) => void
  openAuditByTaskId: (taskId: string) => void
  openAuditByMjId: (mjId: string) => void
  closeAuditDialog: () => void
  viewScope: LogsViewScope
  setViewScope: (scope: LogsViewScope) => void
}

const UsageLogsContext = createContext<UsageLogsContextValue | undefined>(
  undefined
)

export function UsageLogsProvider({ children }: { children: ReactNode }) {
  const { t } = useTranslation()
  const isAdmin = useIsAdmin()
  const { status } = useStatus()
  const canViewRequestAudit =
    isAdmin &&
    Boolean(status?.self_use_mode_enabled || status?.demo_site_enabled)
  const [selectedUserId, setSelectedUserId] = useState<number | null>(null)
  const [userInfoDialogOpen, setUserInfoDialogOpen] = useState(false)
  const [affinityTarget, setAffinityTarget] =
    useState<ChannelAffinityInfo | null>(null)
  const [affinityDialogOpen, setAffinityDialogOpen] = useState(false)
  const [sensitiveVisible, setSensitiveVisible] = useState(true)
  const [auditDialogOpen, setAuditDialogOpen] = useState(false)
  const [auditRecord, setAuditRecord] = useState<RequestAuditRecord | null>(
    null
  )
  const [auditLoading, setAuditLoading] = useState(false)
  const auditRequestSeqRef = useRef(0)

  const openAudit = useCallback(
    async (
      targetId: string,
      loader: (
        id: string,
        includePayloads?: boolean
      ) => ReturnType<typeof getRequestAuditByRequestId>,
      emptyMessage: string
    ) => {
      if (!canViewRequestAudit) return

      if (!targetId) {
        toast.error(emptyMessage)
        return
      }

      const requestSeq = auditRequestSeqRef.current + 1
      auditRequestSeqRef.current = requestSeq
      setAuditLoading(true)

      try {
        const result = await loader(targetId, false)
        if (requestSeq !== auditRequestSeqRef.current) return
        if (result.success && result.data) {
          setAuditRecord(result.data)
          setAuditLoading(false)
          setAuditDialogOpen(true)
        } else {
          setAuditLoading(false)
          toast.error(result.message || t('Failed to load request audit'))
        }
      } catch {
        if (requestSeq !== auditRequestSeqRef.current) return
        setAuditLoading(false)
        toast.error(t('Failed to load request audit'))
      }
    },
    [canViewRequestAudit, t]
  )

  const openAuditByRequestId = useCallback(
    (requestId: string) => {
      void openAudit(
        requestId,
        getRequestAuditByRequestId,
        t('This log has no request ID available')
      )
    },
    [openAudit, t]
  )

  const openAuditByTaskId = useCallback(
    (taskId: string) => {
      void openAudit(
        taskId,
        getRequestAuditByTaskId,
        t('This task has no task ID available')
      )
    },
    [openAudit, t]
  )

  const openAuditByMjId = useCallback(
    (mjId: string) => {
      void openAudit(
        mjId,
        getRequestAuditByMjId,
        t('This drawing task has no task ID available')
      )
    },
    [openAudit, t]
  )

  const closeAuditDialog = useCallback(() => {
    auditRequestSeqRef.current += 1
    setAuditDialogOpen(false)
    setAuditLoading(false)
  }, [])
  useLayoutEffect(() => {
    if (!canViewRequestAudit) {
      closeAuditDialog()
      setAuditRecord(null)
    }
  }, [canViewRequestAudit, closeAuditDialog])

  const [viewScope, setViewScope] = useState<LogsViewScope>('all')

  return (
    <UsageLogsContext.Provider
      value={{
        selectedUserId,
        setSelectedUserId,
        userInfoDialogOpen,
        setUserInfoDialogOpen,
        affinityTarget,
        setAffinityTarget,
        affinityDialogOpen,
        setAffinityDialogOpen,
        sensitiveVisible,
        setSensitiveVisible,
        canViewRequestAudit,
        auditDialogOpen,
        auditRecord,
        auditLoading,
        openAuditByRequestId,
        openAuditByTaskId,
        openAuditByMjId,
        closeAuditDialog,
        viewScope,
        setViewScope,
      }}
    >
      {children}
    </UsageLogsContext.Provider>
  )
}

export function useUsageLogsContext() {
  const context = useContext(UsageLogsContext)
  if (!context) {
    throw new Error('useUsageLogsContext must be used within UsageLogsProvider')
  }
  return context
}

/**
 * Resolves the effective admin scope for usage logs: whether the current
 * user is allowed to view all users' logs (`canManageScope`), and whether
 * their current view preference (`viewScope`) has that scope active
 * (`isAdminView`). Data fetching and admin-only UI should key off
 * `isAdminView` rather than raw role, so an admin who switches to "only
 * mine" is treated exactly like a regular user for that view.
 */
export function useLogsViewScope() {
  const role = useAuthStore((state) => state.auth.user?.role ?? ROLE.GUEST)
  const { viewScope, setViewScope } = useUsageLogsContext()
  const canManageScope = role >= ROLE.ADMIN
  const viewAccess = resolveLogsViewAccess(role, viewScope)
  const isAdminView = viewAccess !== 'self'
  const isRootView = viewAccess === 'root'

  return {
    canManageScope,
    viewScope,
    setViewScope,
    isAdminView,
    isRootView,
    viewAccess,
  }
}
