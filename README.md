# miranda-medical-profile

PWA + Go BFF showing a signed-in user their own medical profile and documents
from the Miranda medical card. See `CLAUDE.md` for architecture and the first-deploy checklist.

```bash
make tools   # once: goimports, golangci-lint, Tailwind CLI
cp config/config.yaml.dist config/config.yaml   # set public_origin
make run     # needs .env with the two *_TOKEN_* variables
make check   # fmt + lint + test
```
