import { SpotlightRoot, SpotlightSearch, SpotlightActionsList } from '@mantine/spotlight';
import Badge from '@/components/Badge';
import ActionIcon from '@/components/ActionIcon';
import { Search, X } from 'lucide-react';

function CommandPaletteRoot({ 
  query, 
  onQueryChange, 
  onClose, 
  onKeyDown,
  currentPage,
  context,
  children 
}) {
  const badgeLabel =
    currentPage === 'resource-roles' ? context.resource?.name :
    currentPage === 'connection-actions' ? context.connection?.name :
    null

  const placeholder =
    currentPage === 'resource-roles'
      ? 'Select a connection...'
      : currentPage === 'connection-actions' 
        ? 'Choose an action...' 
        : 'Search for resources, connections, runbooks...';

  const rightSection = badgeLabel
    ? <Badge
        variant="light"
        color="gray"
        rightSection={
          <ActionIcon size={12} variant="transparent" color="gray" onClick={onKeyDown}>
            <X size={12} />
          </ActionIcon>
        }
      >
        {badgeLabel}
      </Badge>
    : null;

  return (
    <SpotlightRoot
      query={query}
      onQueryChange={onQueryChange}
      onSpotlightClose={onClose}
      shortcut={['mod + K']}
      tagsToIgnore={[]}
      triggerOnContentEditable
      clearQueryOnClose={false}
    >
      <SpotlightSearch
        leftSection={<Search size={16} />}
        placeholder={placeholder}
        onKeyDown={onKeyDown}
        rightSection={rightSection}
        rightSectionWidth={150}
      />
      <SpotlightActionsList>
        {children}
      </SpotlightActionsList>
    </SpotlightRoot>
  );
}

export default CommandPaletteRoot;
