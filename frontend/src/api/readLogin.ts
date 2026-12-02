import { useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// The read-only login of a project made before it existed (EXC-955). The
// password is in this answer only; asking again is refused.
export interface ReadLogin {
  username: string;
  password: string;
}

export const useCreateReadLogin = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => (await api.post<ReadLogin>(`/provision/${projectId}/read-login`)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['credentials', projectId] }),
  });
};
