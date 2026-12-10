import { useMemo, useState } from "react";
import {
  Flex,
  Group,
  Input,
  Paper,
  SimpleGrid,
  Stack,
  Text,
  UnstyledButton,
} from "@mantine/core";
import { Search } from "lucide-react";
import Badge from "@/components/Badge";
import Checkbox from "@/components/Checkbox";
import TextInput from "@/components/TextInput";
import EmptyState from "@/layout/EmptyState";
import {
  FRAMEWORKS,
  catalogProtocolLabel,
  catalogProtocols,
  filterTemplates,
  frameworkLabel,
  sortTemplates,
} from "./catalog";
import classes from "./GuardrailCatalog.module.css";

// The badges a template shows on its card and in its detail.
export function TemplateBadges({ template, added }) {
  return (
    <Group gap="xs">
      {template.default && (
        <Badge variant="active" size="sm">
          Default
        </Badge>
      )}
      {added && (
        <Badge variant="inactive" size="sm">
          Added
        </Badge>
      )}
      {(template.compliance ?? []).map((f) => (
        <Badge key={f} color="gray" variant="light" size="sm">
          {frameworkLabel(f)}
        </Badge>
      ))}
    </Group>
  );
}

function TemplateCard({ template, added, onOpen }) {
  return (
    <UnstyledButton
      className={classes.card}
      onClick={() => onOpen(template)}
      aria-label={template.title}
    >
      <Paper withBorder p="md" h="100%" className={classes.surface}>
        <Stack gap="sm" h="100%" justify="space-between">
          <Stack gap={4}>
            <Text size="sm" fw={600}>
              {template.title}
            </Text>
            <Text size="sm" c="dimmed" lineClamp={2}>
              {template.summary}
            </Text>
          </Stack>
          <Stack gap="xs">
            <Text size="xs" c="dimmed">
              {template.protocols.map(catalogProtocolLabel).join(", ")}
            </Text>
            <TemplateBadges template={template} added={added} />
          </Stack>
        </Stack>
      </Paper>
    </UnstyledButton>
  );
}

function ChipGroup({ label, options, value, onToggle, labelOf }) {
  return (
    <Input.Wrapper label={label} labelElement="div">
      <Group gap="xs" mt="sm">
        {options.map((option) => {
          const on = value.includes(option);
          return (
            <Badge
              key={option}
              component="button"
              type="button"
              size="chip"
              tag
              variant={on ? "filled" : "inactive"}
              aria-pressed={on}
              className={classes.toggle}
              onClick={() => onToggle(option)}
            >
              {labelOf(option)}
            </Badge>
          );
        })}
      </Group>
    </Input.Wrapper>
  );
}

const toggled = (list, item) =>
  list.includes(item) ? list.filter((x) => x !== item) : [...list, item];

// The template gallery. `layout="page"` puts the filters in a side column, as
// the Resource catalog does; `layout="dialog"` stacks them above the cards.
// `lockedProtocols` fixes the protocol filter (a listener's dialog shows only
// what its lanes run) and hides it. `preferredProtocols` sorts the templates
// for those protocols first.
export default function GuardrailGallery({
  templates,
  addedNames,
  onOpen,
  layout = "page",
  lockedProtocols,
  preferredProtocols = [],
}) {
  const [search, setSearch] = useState("");
  const [protocols, setProtocols] = useState([]);
  const [frameworks, setFrameworks] = useState([]);

  const scoped = useMemo(
    () =>
      lockedProtocols
        ? templates.filter((t) =>
            t.protocols.some((p) => lockedProtocols.includes(p)),
          )
        : templates,
    [templates, lockedProtocols],
  );
  const protocolOptions = useMemo(() => catalogProtocols(scoped), [scoped]);
  const frameworkOptions = FRAMEWORKS.map((f) => f.id).filter((id) =>
    scoped.some((t) => (t.compliance ?? []).includes(id)),
  );
  const visible = sortTemplates(
    filterTemplates(scoped, { search, protocols, frameworks }),
    preferredProtocols,
  );
  const dialog = layout === "dialog";

  const filters = (
    <Stack gap={dialog ? "md" : "xlAlt"}>
      <TextInput
        label={dialog ? undefined : "Search"}
        aria-label="Search templates"
        placeholder="DROP, PII, admin paths"
        leftSection={<Search size={16} />}
        value={search}
        onChange={(e) => setSearch(e.currentTarget.value)}
      />
      {!lockedProtocols && dialog && (
        <ChipGroup
          label="Protocol"
          options={protocolOptions}
          value={protocols}
          onToggle={(p) => setProtocols((cur) => toggled(cur, p))}
          labelOf={catalogProtocolLabel}
        />
      )}
      {!lockedProtocols && !dialog && (
        <Checkbox.Group
          label="Protocol"
          value={protocols}
          onChange={setProtocols}
        >
          <Stack gap="sm" mt="sm">
            {protocolOptions.map((p) => (
              <Checkbox
                key={p}
                value={p}
                label={catalogProtocolLabel(p)}
                classNames={{ input: classes.toggle, label: classes.toggle }}
              />
            ))}
          </Stack>
        </Checkbox.Group>
      )}
      {frameworkOptions.length > 0 && (
        <ChipGroup
          label="Compliance"
          options={frameworkOptions}
          value={frameworks}
          onToggle={(f) => setFrameworks((cur) => toggled(cur, f))}
          labelOf={frameworkLabel}
        />
      )}
    </Stack>
  );

  const grid =
    visible.length > 0 ? (
      <SimpleGrid
        cols={dialog ? { base: 1, sm: 2 } : { base: 1, sm: 2, lg: 3 }}
        spacing="md"
      >
        {visible.map((t) => (
          <TemplateCard
            key={t.id}
            template={t}
            added={addedNames.has(t.id)}
            onOpen={onOpen}
          />
        ))}
      </SimpleGrid>
    ) : (
      <EmptyState
        compact
        title="No templates match your filters"
        description="Try clearing the filters."
      />
    );

  if (dialog) {
    return (
      <Stack gap="lg">
        {filters}
        {grid}
      </Stack>
    );
  }
  return (
    <Flex
      direction={{ base: "column", md: "row" }}
      gap="xxlAlt"
      align="flex-start"
    >
      <Stack
        component="aside"
        aria-label="Filters"
        w={{ base: "100%", md: 260 }}
      >
        {filters}
      </Stack>
      <Stack flex={1} miw={0} w="100%">
        {grid}
      </Stack>
    </Flex>
  );
}
