import { useState, useMemo, useCallback, useEffect, useRef, lazy, Suspense } from 'react';
import { SortingState } from '@tanstack/react-table';
import { useTranslation } from 'react-i18next';
import { useDebounce } from '@/hooks/use-debounce';
import { usePaginationSearch } from '@/hooks/use-pagination-search';
import { usePermissions } from '@/hooks/usePermissions';
import { queryLoadFailed } from '@/lib/query-load';
import { Main } from '@/components/layout/main';
import { PageHeader } from '@/components/layout/page-header';
import { createColumns } from './components/channels-columns';
import { ChannelsErrorBanner } from './components/channels-error-banner';
import { ChannelsPrimaryButtons } from './components/channels-primary-buttons';
import { ChannelsTable } from './components/channels-table';
import { ChannelsTypeTabs } from './components/channels-type-tabs';
import ChannelsProvider, { useChannels } from './context/channels-context';
import {
  DEFAULT_CHANNEL_COLUMN_VISIBILITY,
  parseChannelColumnVisibility,
  useQueryChannels,
  useChannelTypes,
  useErrorChannelsCount,
  useChannelProbeData,
  type ChannelListColumnVisibility,
} from './data/channels';
import { useQuotaRoutingSettings } from '@/features/system/data/system';
import { useQueryClient } from '@tanstack/react-query';
import { useAuthStore } from '@/stores/authStore';

const ChannelsDialogs = lazy(() => import('./components/channels-dialogs').then((m) => ({ default: m.ChannelsDialogs })));

function ChannelsContent() {
  const { t } = useTranslation();
  const { channelPermissions, hasSystemScope } = usePermissions();
  const { data: quotaRoutingSettings } = useQuotaRoutingSettings();
  const queryClient = useQueryClient();
  const authUserId = useAuthStore((state) => state.auth.user?.id);
  const canReadSystemSettings = hasSystemScope('read_settings');
  const quotaRoutingCacheKey = `${authUserId ?? 'signed-out'}:${canReadSystemSettings}`;
  const previousQuotaRoutingCacheKey = useRef<string | undefined>(undefined);
  // 只展示 effect 已经确认过缓存键的设置：首次提交和缓存键刚变化的那次提交都先不展示。
  // 渲染要用的确认结果放在 state，effect 自己的记账留在 ref。
  const [confirmedQuotaRoutingCacheKey, setConfirmedQuotaRoutingCacheKey] = useState<string>();
  const currentQuotaRoutingSettings = confirmedQuotaRoutingCacheKey === quotaRoutingCacheKey ? quotaRoutingSettings : undefined;
  useEffect(() => {
    const previousKey = previousQuotaRoutingCacheKey.current;
    if (previousKey === quotaRoutingCacheKey) return;
    previousQuotaRoutingCacheKey.current = quotaRoutingCacheKey;
    if (previousKey != null) {
      void queryClient.removeQueries({ queryKey: ['quotaRoutingSettings'] });
    }
    setConfirmedQuotaRoutingCacheKey(quotaRoutingCacheKey);
  }, [queryClient, quotaRoutingCacheKey]);
  const { showTypeTabs } = useChannels();
  const { pageSize, setCursors, setPageSize, resetCursor, paginationArgs } = usePaginationSearch({
    defaultPageSize: 20,
    pageSizeStorageKey: 'channels-table-page-size',
  });
  const [nameFilter, setNameFilter] = useState<string>('');
  const [typeFilter, setTypeFilter] = useState<string[]>([]);
  const [statusFilter, setStatusFilter] = useState<string[]>([]);
  const [tagFilter, setTagFilter] = useState<string>('');
  const [modelFilter, setModelFilter] = useState<string>('');
  const [selectedTypeTab, setSelectedTypeTab] = useState<string>('all');
  const [showErrorOnly, setShowErrorOnly] = useState<boolean>(false);
  const [sorting, setSorting] = useState<SortingState>(() => {
    const stored = localStorage.getItem('channels-table-sorting');
    if (stored) {
      try {
        return JSON.parse(stored);
      } catch {
        return [{ id: 'createdAt', desc: true }];
      }
    }
    return [{ id: 'createdAt', desc: true }];
  });
  const [columnVisibility, setColumnVisibility] = useState<ChannelListColumnVisibility>(() => {
    const stored = localStorage.getItem('channels-table-column-visibility');
    if (!stored) return DEFAULT_CHANNEL_COLUMN_VISIBILITY;
    try {
      return parseChannelColumnVisibility(JSON.parse(stored));
    } catch {
      return DEFAULT_CHANNEL_COLUMN_VISIBILITY;
    }
  });

  useEffect(() => {
    localStorage.setItem('channels-table-sorting', JSON.stringify(sorting));
  }, [sorting]);

  // 隐藏服务商标签页时回到「全部」：选中标签在渲染期调整；
  // 分页游标在 URL 里，等提交后由 effect 重置（隐藏期间标签只会因上面的调整而变化）。
  if (!showTypeTabs && selectedTypeTab !== 'all') {
    setSelectedTypeTab('all');
  }
  const committedTypeTab = useRef(selectedTypeTab);
  useEffect(() => {
    const previousTypeTab = committedTypeTab.current;
    committedTypeTab.current = selectedTypeTab;
    if (!showTypeTabs && previousTypeTab !== selectedTypeTab) {
      resetCursor();
    }
  }, [showTypeTabs, selectedTypeTab, resetCursor]);

  // Fetch channel types for tabs
  const { data: channelTypeCounts = [] } = useChannelTypes(statusFilter.length > 0 ? statusFilter : ['enabled', 'disabled']);

  // Fetch error channels count independently
  const { data: errorCount = 0 } = useErrorChannelsCount();

  // Debounce the name filter to avoid excessive API calls
  const debouncedNameFilter = useDebounce(nameFilter, 300);

  // Get types for the selected tab
  const tabFilteredTypes = useMemo(() => {
    if (selectedTypeTab === 'all') {
      return [];
    }
    // Filter types that start with the selected prefix
    return channelTypeCounts.filter(({ type }) => type.startsWith(selectedTypeTab)).map(({ type }) => type);
  }, [selectedTypeTab, channelTypeCounts]);

  // Build where clause with filters using useMemo
  const whereClause = useMemo(() => {
    const where: Record<string, string | string[] | boolean> = {};
    if (debouncedNameFilter) {
      where.nameContainsFold = debouncedNameFilter;
    }
    // Combine tab filter with manual type filter
    const combinedTypeFilter = [...typeFilter];
    if (tabFilteredTypes.length > 0) {
      // If tab is selected, use tab types
      combinedTypeFilter.push(...tabFilteredTypes);
    }
    if (combinedTypeFilter.length > 0) {
      where.typeIn = Array.from(new Set(combinedTypeFilter)); // Remove duplicates
    }
    if (statusFilter.length > 0) {
      where.statusIn = statusFilter;
    } else {
      // By default, exclude archived channels when no status filter is applied
      where.statusIn = ['enabled', 'disabled'];
    }
    if (showErrorOnly) {
      where.errorMessageNotNil = true;
    }
    return Object.keys(where).length > 0 ? where : undefined;
  }, [debouncedNameFilter, tabFilteredTypes, statusFilter, showErrorOnly]);

  const currentOrderBy = useMemo(() => {
    if (sorting.length === 0) {
      return { field: 'CREATED_AT', direction: 'DESC' } as const;
    }
    const [primary] = sorting;
    switch (primary.id) {
      case 'orderingWeight':
        return { field: 'ORDERING_WEIGHT', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      case 'name':
        return { field: 'NAME', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      case 'status':
        return { field: 'STATUS', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      case 'provider':
      case 'type':
        return { field: 'TYPE', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      case 'createdAt':
        return { field: 'CREATED_AT', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      case 'updatedAt':
        return { field: 'UPDATED_AT', direction: primary.desc ? 'DESC' : 'ASC' } as const;
      default:
        return { field: 'CREATED_AT', direction: 'DESC' } as const;
    }
  }, [sorting]);

  const {
    data,
    isLoading,
    isFetching,
    failureCount,
    errorUpdateCount,
    refetch,
    error: _error,
  } = useQueryChannels({
    ...paginationArgs,
    where: whereClause,
    orderBy: currentOrderBy,
    hasTag: tagFilter || undefined,
    model: modelFilter || undefined,
    columnVisibility,
  });

  const channelIDs = useMemo(() => {
    return data?.edges?.map((edge) => edge.node.id) || [];
  }, [data?.edges]);

  const { data: probeData } = useChannelProbeData(channelIDs, { enabled: columnVisibility.health !== false });

  // 先取出 edges / pageInfo，让手动记忆化的依赖与回调里实际读取的值一致。
  const edges = data?.edges;
  const pageInfo = data?.pageInfo;

  const channelsWithProbeData = useMemo(() => {
    if (!edges) return [];
    
    const probeMap = new Map(probeData?.map((probe) => [probe.channelID, probe.points]) || []);
    
    return edges.map((edge) => ({
      ...edge.node,
      probePoints: probeMap.get(edge.node.id) || [],
    }));
  }, [edges, probeData]);

  const handleNextPage = useCallback(() => {
    if (pageInfo?.hasNextPage && pageInfo?.endCursor) {
      setCursors(pageInfo.startCursor ?? undefined, pageInfo.endCursor ?? undefined, 'after');
    }
  }, [pageInfo, setCursors]);

  const handlePreviousPage = useCallback(() => {
    if (pageInfo?.hasPreviousPage) {
      setCursors(pageInfo.startCursor ?? undefined, pageInfo.endCursor ?? undefined, 'before');
    }
  }, [pageInfo, setCursors]);

  const handlePageSizeChange = useCallback(
    (newPageSize: number) => {
      setPageSize(newPageSize);
    },
    [setPageSize]
  );

  const handleNameFilterChange = useCallback(
    (filter: string) => {
      setNameFilter(filter);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const handleTypeFilterChange = useCallback(
    (filters: string[]) => {
      setTypeFilter(filters);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const handleTabChange = useCallback(
    (tab: string) => {
      setSelectedTypeTab(tab);
      setTypeFilter([]);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [setSelectedTypeTab, setTypeFilter]
  );

  const handleStatusFilterChange = useCallback(
    (filters: string[]) => {
      setStatusFilter(filters);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const handleTagFilterChange = useCallback(
    (filter: string) => {
      setTagFilter(filter);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const handleModelFilterChange = useCallback(
    (filter: string) => {
      setModelFilter(filter);
      resetCursor();
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const handleFilterErrorChannels = useCallback(() => {
    setShowErrorOnly(true);
    resetCursor();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const handleExitErrorOnlyMode = useCallback(() => {
    setShowErrorOnly(false);
    resetCursor();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const columns = useMemo(
     () => createColumns(t, channelPermissions.canWrite, currentQuotaRoutingSettings?.defaultMode),
     [t, channelPermissions.canWrite, currentQuotaRoutingSettings?.defaultMode]
  );

  return (
    <div className='flex min-w-0 flex-1 flex-col overflow-hidden'>
      <ChannelsErrorBanner
        errorCount={errorCount}
        onFilterErrorChannels={handleFilterErrorChannels}
        showErrorOnly={showErrorOnly}
        onExitErrorOnlyMode={handleExitErrorOnlyMode}
      />
      <ChannelsTypeTabs typeCounts={channelTypeCounts} selectedTab={selectedTypeTab} onTabChange={handleTabChange} className={showTypeTabs ? '' : 'hidden'} />
      <ChannelsTable
        loading={isLoading}
        loadFailed={queryLoadFailed({ data, failureCount, errorUpdateCount })}
        fetching={isFetching}
        onRetry={refetch}
        data={channelsWithProbeData}
        columns={columns}
        pageInfo={data?.pageInfo}
        pageSize={pageSize}
        totalCount={data?.totalCount}
        nameFilter={nameFilter}
        typeFilter={typeFilter}
        statusFilter={statusFilter}
        tagFilter={tagFilter}
        modelFilter={modelFilter}
        selectedTypeTab={selectedTypeTab}
        showErrorOnly={showErrorOnly}
        sorting={sorting}
        onSortingChange={setSorting}
        onExitErrorOnlyMode={handleExitErrorOnlyMode}
        onNextPage={handleNextPage}
        onPreviousPage={handlePreviousPage}
        onPageSizeChange={handlePageSizeChange}
        onResetCursor={resetCursor}
        onNameFilterChange={handleNameFilterChange}
        onTypeFilterChange={handleTypeFilterChange}
        onStatusFilterChange={handleStatusFilterChange}
        onTagFilterChange={handleTagFilterChange}
        onModelFilterChange={handleModelFilterChange}
        columnVisibility={columnVisibility}
        onColumnVisibilityChange={setColumnVisibility}
        canWrite={channelPermissions.canWrite}
      />
    </div>
  );
}

export default function ChannelsManagement() {
  const { t } = useTranslation();

  return (
    <ChannelsProvider>
      <PageHeader title={t('channels.title')} description={t('channels.description')} actions={<ChannelsPrimaryButtons />} actionLayout='scroll' />

      <Main fixed className='py-2 sm:py-6 [--page-body-min-height:34rem]'>
        <ChannelsContent />
      </Main>
      <Suspense fallback={null}>
        <ChannelsDialogs />
      </Suspense>
    </ChannelsProvider>
  );
}
