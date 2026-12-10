package com.upseek;

import static com.tngtech.archunit.core.domain.JavaCall.Predicates.target;
import static com.tngtech.archunit.core.domain.properties.HasName.Predicates.nameMatching;
import static com.tngtech.archunit.lang.syntax.ArchRuleDefinition.noClasses;
import static com.tngtech.archunit.library.Architectures.layeredArchitecture;
import static com.tngtech.archunit.library.dependencies.SlicesRuleDefinition.slices;

import com.tngtech.archunit.core.importer.ImportOption;
import com.tngtech.archunit.junit.AnalyzeClasses;
import com.tngtech.archunit.junit.ArchTest;
import com.tngtech.archunit.lang.ArchRule;

/**
 * Compile-time architectural guardrails enforced on every {@code mvn test}:
 * 1. Strict 7-package acyclic DAG: core <- dal <- {storage, system} <- search <- pipeline <- catalog.
 * 2. Zero circular dependencies across top-level packages (and sub-packages).
 * 3. P0 safety invariant: physical S3 deleteObject* calls are restricted strictly to com.upseek.storage.
 * 4. DAL encapsulation: raw Spring JDBC ({@code JdbcTemplate}, row mappers, etc.) is confined strictly to com.upseek.dal.
 */
@AnalyzeClasses(packages = "com.upseek", importOptions = ImportOption.DoNotIncludeTests.class)
class ArchitectureTest {

    @ArchTest
    static final ArchRule strictSevenPackageDag = layeredArchitecture()
            .consideringOnlyDependenciesInLayers()
            .optionalLayer("Core").definedBy("com.upseek.core..")
            .optionalLayer("Dal").definedBy("com.upseek.dal..")
            .optionalLayer("Storage").definedBy("com.upseek.storage..")
            .optionalLayer("System").definedBy("com.upseek.system..")
            .optionalLayer("Search").definedBy("com.upseek.search..")
            .optionalLayer("Pipeline").definedBy("com.upseek.pipeline..")
            .optionalLayer("Catalog").definedBy("com.upseek.catalog..")
            .whereLayer("Catalog").mayNotBeAccessedByAnyLayer()
            .whereLayer("Pipeline").mayOnlyBeAccessedByLayers("Catalog")
            .whereLayer("Search").mayOnlyBeAccessedByLayers("Pipeline", "Catalog")
            .whereLayer("System").mayOnlyBeAccessedByLayers("Search", "Pipeline", "Catalog")
            .whereLayer("Storage").mayOnlyBeAccessedByLayers("Search", "Pipeline", "Catalog")
            .whereLayer("Dal").mayOnlyBeAccessedByLayers("Storage", "System", "Search", "Pipeline", "Catalog")
            .whereLayer("Core").mayOnlyBeAccessedByLayers("Dal", "Storage", "System", "Search", "Pipeline", "Catalog");

    @ArchTest
    static final ArchRule noCyclesAcrossTopLevelPackages = slices()
            .matching("com.upseek.(*)..")
            .should()
            .beFreeOfCycles();

    @ArchTest
    static final ArchRule noDirectS3DeletionOutsideStorage = noClasses()
            .that()
            .resideOutsideOfPackage("com.upseek.storage..")
            .should()
            .callMethodWhere(target(nameMatching("deleteObject.*")))
            .allowEmptyShould(true);

    @ArchTest
    static final ArchRule noDirectJdbcTemplateOutsideDal = noClasses()
            .that()
            .resideOutsideOfPackage("com.upseek.dal..")
            .should()
            .dependOnClassesThat()
            .resideInAPackage("org.springframework.jdbc.core..");
}
