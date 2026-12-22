import { createFileRoute, Navigate } from '@tanstack/react-router';
import { useTenant } from '@/hooks/use-tenant';
import { RouteGuard } from '@/components/route-guard';
import { Skeleton } from '@/components/ui/skeleton';
import Dashboard from '@/features/dashboard';

// "/" is the dashboard for those who may open it; everyone else is sent to their own home page
// (billing for tenants, the playground otherwise) instead of a forbidden page.
function HomeRoute() {
  const { homePath } = useTenant();

  if (homePath === '/') {
    return (
      <RouteGuard requiredScopes={['read_dashboard']} scopeLevel='system'>
        <Dashboard />
      </RouteGuard>
    );
  }
  if (homePath) {
    return <Navigate to={homePath} replace />;
  }
  return (
    <div className='space-y-4 p-6'>
      <Skeleton className='h-8 w-48' />
      <Skeleton className='h-4 w-32' />
    </div>
  );
}

export const Route = createFileRoute('/_authenticated/')({
  component: HomeRoute,
});
