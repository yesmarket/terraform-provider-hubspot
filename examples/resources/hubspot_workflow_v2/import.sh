# Workflows are imported using their ID (visible in the workflow URL in the
# HubSpot UI). The first plan after an import shows definition_json changing to
# your configured text; applying it writes the configured definition.
terraform import hubspot_workflow_v2.tag_request '1234567890'

# OpenTofu uses the same ID:
tofu import hubspot_workflow_v2.tag_request '1234567890'
