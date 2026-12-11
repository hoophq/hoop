import { useEffect } from 'react'
import { Navigate, useSearchParams } from 'react-router-dom'
import PageLoader from '@/components/PageLoader'
import EmptyState from '@/layout/EmptyState'
import { useConnectionsMetadataStore } from '@/stores/useConnectionsMetadataStore'
import { isReactSetup, setupConfigFor } from '@/pages/Resources/Setup/catalog'

/**
 * Picks what /resources/new renders for `?type=`. Used in Router.jsx only:
 *
 *   <ByResourceSetup react={<Page adminOnly><ResourceSetup /></Page>} unsupported={...} />
 *
 * `?type=` is a catalog id. A subtype in REACT_SETUP_SUBTYPES renders `react`;
 * any other known id renders `unsupported`. No id, or an unknown one, goes
 * back to `catalogPath`.
 */
export default function ByResourceSetup({ react, unsupported, catalogPath = '/resource-catalog' }) {
  const [searchParams] = useSearchParams()
  const catalogId = searchParams.get('type')
  const metadata = useConnectionsMetadataStore((s) => s.metadata)
  const error = useConnectionsMetadataStore((s) => s.error)
  const load = useConnectionsMetadataStore((s) => s.load)

  useEffect(() => {
    if (catalogId) load()
  }, [catalogId, load])

  // The MCP OAuth popup returns here without ?type=; its opener reads this URL.
  if (searchParams.get('mcp_oauth')) {
    return (
      <EmptyState
        title="MCP authorization"
        description="Return to the resource setup window. You can close this one."
      />
    )
  }
  if (!catalogId) return <Navigate to={catalogPath} replace />
  const config = setupConfigFor(catalogId, metadata?.connections)
  if (config && !isReactSetup(config)) return unsupported
  if (!metadata) {
    if (!error) return <PageLoader h={400} />
    return (
      <EmptyState
        title="Could not load the resource catalog"
        description={error}
        action={{ label: 'Try again', onClick: load }}
      />
    )
  }
  if (!config) return <Navigate to={catalogPath} replace />
  return react
}
