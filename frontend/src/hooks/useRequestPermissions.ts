import { useMemo } from 'react';
import { useAuthStore } from '@/stores/authStore';
import { useSelectedProjectId } from '@/stores/projectStore';
import { useMe } from '@/features/auth/data/auth';

export interface RequestPermissions {
  canViewUsers: boolean;
  canViewApiKeys: boolean;
  canViewChannels: boolean;
  canViewRoles: boolean;
  canViewCallerUser: boolean;
}

/** Returns request-view permissions for the selected project's effective scopes. */
export function useRequestPermissions(): RequestPermissions {
  const { user: authUser } = useAuthStore((state) => state.auth);
  const { data: meData } = useMe();
  const selectedProjectId = useSelectedProjectId();

  // Use data from me query if available, otherwise fall back to auth store
  const user = meData || authUser;
  const systemScopes = user?.scopes || [];
  const isOwner = user?.isOwner || false;
  const projects = user?.projects;

  // Get project-level scopes for the selected project
  const projectScopes = useMemo(() => {
    if (!selectedProjectId || !projects) {
      return [];
    }
    const project = projects.find((p) => p.projectID === selectedProjectId);
    return project?.effectiveScopes || project?.scopes || [];
  }, [selectedProjectId, projects]);

  const isProjectOwner = useMemo(() => {
    if (isOwner) return true;
    return projects?.some((project) => project.projectID === selectedProjectId && project.isOwner) ?? false;
  }, [isOwner, selectedProjectId, projects]);

  const permissions = useMemo(() => {
    // 合并系统级和项目级权限
    const userScopes = [...systemScopes, ...projectScopes];
    // Channels are system-level: the backend returns them only to the owner and read_channels holders, never to a
    // project owner as such (e.g. a commercial tenant in its personal project).
    const canViewChannels = isOwner || systemScopes.includes('*') || systemScopes.includes('read_channels');

    // Owner用户拥有所有权限
    if (isProjectOwner || userScopes.includes('*')) {
      return {
        canViewUsers: true,
        canViewApiKeys: true,
        canViewChannels,
        canViewRoles: true,
        canViewCallerUser: isProjectOwner,
      };
    }

    return {
      canViewUsers: userScopes.includes('read_users'),
      canViewApiKeys: userScopes.includes('read_api_keys'),
      canViewChannels,
      canViewRoles: userScopes.includes('read_roles'),
      canViewCallerUser: false,
    };
  }, [systemScopes, projectScopes, isOwner, isProjectOwner]);

  return permissions;
}
