---
name: ephemeral-aws-parity
description: Use ao implementar ou testar código em validations/, LocalStack, tflocal, Testcontainers ou o comparador diferencial de paridade.
---

# MigrationCore — Paridade Efêmera AWS e Isolamento Twin

Esta skill define as invariantes obrigatórias para qualquer código em `validations/` ou infraestrutura efêmera envolvendo Docker, Testcontainers, LocalStack, `tflocal` e testes diferenciais.

## Regras Obrigatórias

### 1. Isolamento Total de Rede Docker e Portas Dinâmicas
- **Nunca hardcode portas fixas no host** (como `5432`, `4566` ou `8080`) ao subir containers via `testcontainers-go` ou Docker SDK. Sempre use bindings dinâmicos no loopback (`127.0.0.1:0`) e consulte a porta mapeada em runtime.
- Separe rigorosamente os ambientes *legacy* e *target* em duas redes Docker distintas (`mc-<run_id>-legacy` e `mc-<run_id>-target`) criadas com `Internal: true` (sem acesso à internet externa ou AWS real).
- Monte o código/volume do ambiente *legacy* sempre em modo somente leitura (`:ro`) e injete exclusivamente credenciais AWS dummy (`test`/`test`) apontando para o LocalStack da rede *target*.

### 2. Validação Determinística de Efeitos Colaterais
Toda comparação diferencial entre *legacy* e *target* deve seguir o pipeline determinístico de `docs/03-data-contracts.md`:
- **HTTP:** Aplicar whitelist de headers, `ignore_json_paths`, `regex_scrubbers`, ordenação de arrays configuráveis, `float_epsilon` e `timestamp_tolerance_ms` antes de comparar payloads.
- **PostgreSQL:** Executar o mesmo `seed_sql` nos dois bancos e comparar o diff de linhas/mutações por tabela monitorada, com reset determinístico entre casos quando `reset_between_cases: true`.
- **AWS (LocalStack Community + `tflocal`):** Provisionar recursos via `tflocal init` / `tflocal apply` e inspecionar de forma determinística mensagens em filas **SQS** (incluindo desvios para **DLQ**), objetos no **S3** (chave, tamanho, `Content-Type`, SHA-256) e itens no **DynamoDB**.

### 3. Teardown Limpo Garantido (Mesmo em Falha ou Pânico)
- Todo container, rede Docker, volume temporário e `git worktree` deve possuir limpeza garantida via `defer` / `t.Cleanup` / `context` de cancelamento, além dos labels `mc.managed=true` e `mc.run_id=<run_id>` para varredura pelo Testcontainers Ryuk.
- Em testes de integração, valide que nenhum recurso Docker ou worktree órfão permanece ativo após erro, timeout ou panic.
