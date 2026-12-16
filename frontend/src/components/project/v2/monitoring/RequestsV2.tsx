import { useState } from 'react';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { useRequestCharts } from '../../../../hooks/useRequestCharts';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { REQUEST_RANGES, type RequestRange } from '../../../../utils/requestCharts';
import { LoadingRows, ProjectPage } from '../ProjectPage';
import { RequestCharts, RequestSummary, Segmented } from './RequestsParts';

// GraphQL, REST, auth and realtime traffic of the project, sampled every minute.
export function RequestsV2() {
  const projectId = useRouteProjectId();
  const [range, setRange] = useState<RequestRange>('1h');
  const { data, isLoading, isError, refetch } = useRequestCharts(projectId, range);
  return (
    <ProjectPage testId="requests-page" title="Requests" description="GraphQL, REST, auth and realtime traffic of this project, sampled every minute."
      actions={<Segmented options={REQUEST_RANGES} value={range} onChange={setRange} label={(option) => option} name="Time range" />}>
      {isLoading && <LoadingRows label="Fetching request metrics" />}
      {isError && !data && <ErrorState title="Request metrics could not be loaded" onRetry={() => { void refetch(); }}>Nothing was changed; try again in a moment.</ErrorState>}
      {data && (
        <>
          <RequestSummary charts={data} />
          <RequestCharts charts={data} range={range} />
        </>
      )}
    </ProjectPage>
  );
}
